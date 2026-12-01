import { test } from "node:test";
import assert from "node:assert";
import { Network, GenericContainer, Wait } from "testcontainers";
import axios from "axios";

const TEMPO_URL = "http://localhost:3200";
const LOKI_URL = "http://localhost:3100";

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

function sleep(ms: number): Promise<void> {
  return new Promise((r) => setTimeout(r, ms));
}

// Poll Loki until a log matching the LogQL query appears.
// Uses a 10-minute look-back so logs buffered before the query window are included.
async function waitForLogInLoki(
  query: string,
  attempts = 30,
  intervalMs = 2000
): Promise<string> {
  for (let i = 0; i < attempts; i++) {
    const nowNs = BigInt(Date.now()) * 1_000_000n;
    const startNs = nowNs - 600_000_000_000n; // 10 min look-back
    try {
      const res = await axios.get(`${LOKI_URL}/loki/api/v1/query_range`, {
        params: {
          query,
          start: startNs.toString(),
          end: nowNs.toString(),
          limit: 5,
        },
      });
      for (const stream of res.data?.data?.result ?? []) {
        for (const [, line] of stream.values ?? []) {
          console.log(`  [Loki] Found: "${(line as string).trim().slice(0, 120)}"`);
          return line as string;
        }
      }
    } catch {
      // retry on network/parse error
    }
    await sleep(intervalMs);
  }
  throw new Error(
    `No log found in Loki for query "${query}" after ${(attempts * intervalMs) / 1000}s`
  );
}

// Poll Loki for an autolog (spanlog) with the given traceId in structured metadata.
async function verifyAutologInLoki(traceId: string, attempts = 30, intervalMs = 2000): Promise<void> {
  const query = `{job="alloy"} | trace_id="${traceId}"`;
  for (let i = 0; i < attempts; i++) {
    const nowNs = BigInt(Date.now()) * 1_000_000n;
    const startNs = nowNs - 600_000_000_000n; // 10 min look-back
    try {
      const res = await axios.get(`${LOKI_URL}/loki/api/v1/query_range`, {
        params: {
          query,
          start: startNs.toString(),
          end: nowNs.toString(),
          limit: 5,
        },
      });
      const streams = res.data?.data?.result ?? [];
      if (streams.length > 0) {
        console.log(`  [Loki] Found correlated spanlog for traceId=${traceId}`);
        return;
      }
    } catch {
      // retry on network/parse error
    }
    await sleep(intervalMs);
  }
  throw new Error(
    `No correlated spanlog found in Loki for traceId="${traceId}" after ${(attempts * intervalMs) / 1000}s`
  );
}

// Poll Tempo until a root span matching httpMethod+path is found.
// Returns the full trace and its traceID.
async function getTraceByHttpOperation(
  httpMethod: string,
  path: string,
  attempts = 30,
  intervalMs = 2000
): Promise<{ trace: any; traceId: string }> {
  const expectedName = `${httpMethod} ${path}`;
  for (let i = 0; i < attempts; i++) {
    try {
      const searchRes = await axios.get(`${TEMPO_URL}/api/search`);
      const traces: any[] = searchRes.data?.traces ?? [];
      const match = [...traces]
        .sort((a, b) =>
          BigInt(b.startTimeUnixNano) > BigInt(a.startTimeUnixNano) ? 1 : -1
        )
        .find((t) => t.rootTraceName === expectedName);
      if (match) {
        const traceRes = await axios.get(`${TEMPO_URL}/api/traces/${match.traceID}`);
        if (traceRes.data) {
          console.log(`  [Tempo] Found trace ${match.traceID} for "${expectedName}"`);
          return { trace: traceRes.data, traceId: match.traceID };
        }
      }
    } catch {
      // retry
    }
    await sleep(intervalMs);
  }
  throw new Error(`Trace "${expectedName}" not found in Tempo after ${attempts} attempts`);
}

// Flatten all spans from a Tempo trace response.
function collectSpans(trace: any): any[] {
  const spans: any[] = [];
  for (const batch of trace.batches ?? trace.resourceSpans ?? []) {
    for (const scope of batch.scopeSpans ?? []) {
      spans.push(...(scope.spans ?? []));
    }
  }
  return spans;
}

// Return a span attribute value by key, or null.
function getAttr(span: any, key: string): string | number | boolean | null {
  const attr = (span.attributes ?? []).find((a: any) => a.key === key);
  if (!attr) return null;
  return attr.value.stringValue ?? attr.value.intValue ?? attr.value.boolValue ?? null;
}

// Return true if targetId is an ancestor of startId in the span tree.
function isDescendant(allSpans: any[], startId: string, targetId: string): boolean {
  let cur: string | null = startId;
  while (cur) {
    if (cur === targetId) return true;
    const parent = allSpans.find((s) => s.spanId === cur);
    cur = parent?.parentSpanId ?? null;
  }
  return false;
}

// ---------------------------------------------------------------------------
// E2E test
// ---------------------------------------------------------------------------

test("E2E: Beyla eBPF traces + Alloy Docker log collection", { timeout: 300000 }, async (t) => {
  console.log("Starting containers...");
  const network = await new Network().start();

  const postgresContainer = await new GenericContainer("postgres:14.5-alpine")
    .withNetwork(network)
    .withNetworkAliases("db")
    .withExposedPorts(5432)
    .withEnvironment({
      POSTGRES_USER: "postgres",
      POSTGRES_PASSWORD: "mythical",
      POSTGRES_DB: "postgres",
    })
    .withWaitStrategy(Wait.forLogMessage(/database system is ready to accept connections/))
    .start();

  const appContainer = await new GenericContainer("go-fiber-app:test")
    .withNetwork(network)
    .withExposedPorts(8080)
    .withLabels({ app: "go-fiber-app" })
    .withEnvironment({
      DATABASE_URL:
        "postgres://postgres:mythical@db:5432/postgres?sslmode=disable",
      PORT: "8080",
    })
    .withWaitStrategy(Wait.forHttp("/health", 8080))
    .start();

  const appUrl = `http://localhost:${appContainer.getMappedPort(8080)}`;
  console.log(`App URL: ${appUrl}`);

  // Give Beyla time to discover the new process via eBPF uprobes, and give
  // Alloy's discovery.docker (5s refresh) time to pick up the new container.
  console.log("Waiting 20s for Beyla process discovery and Alloy Docker log refresh...");
  await sleep(20000);

  // ── Subtest 1: GET /health → zerolog → Loki via Docker log scraping ─────────
  //
  // Hitting /health causes the app's zerolog (ConsoleWriter→stderr) to emit:
  //   "Health check completed database_status=healthy"
  // Docker captures stderr, Alloy's loki.source.docker tails it, Loki ingests it.
  // We assert the log appears in Loki under {job="docker"}.
  // No trace-ID or span-ID assertions are made here.
  await t.test(
    "GET /health: zerolog stdout appears in Loki via Docker log scraping",
    async () => {
      const res = await axios.get(`${appUrl}/health`);
      assert.strictEqual(res.status, 200, "GET /health must return 200");

      // Allow pipeline to flush: Docker → Alloy → Loki
      await sleep(5000);

      const line = await waitForLogInLoki(`{job="docker"} |= "Health check"`);
      assert.ok(line.length > 0, "zerolog health-check log must be non-empty");

      // Now check if there is a correlated spanlog in Loki for this trace
      const { traceId } = await getTraceByHttpOperation("GET", "/health");
      await verifyAutologInLoki(traceId);
    }
  );

  // ── Subtest 2: POST /items → Tempo trace with DB INSERT ancestry ─────────────
  await t.test(
    "POST /items: HTTP server span and DB INSERT ancestry in Tempo",
    async () => {
      const postRes = await axios.post(`${appUrl}/items`, { title: "E2E Item" });
      assert.strictEqual(postRes.status, 201, "POST /items must return 201");
      console.log(`  Created item id=${postRes.data?.id}`);

      await sleep(5000);

      const { trace, traceId } = await getTraceByHttpOperation("POST", "/items");
      const allSpans = collectSpans(trace);

      const httpSpan = allSpans.find(
        (s) => s.name === "POST /items" && s.kind === "SPAN_KIND_SERVER"
      );
      assert.ok(httpSpan, "HTTP server span (POST /items) must exist in Tempo");

      const dbSpan = allSpans.find((s) => {
        const sys = getAttr(s, "db.system.name") ?? getAttr(s, "db.system");
        const op = getAttr(s, "db.operation.name") ?? getAttr(s, "db.operation");
        return sys === "postgresql" && op === "INSERT";
      });
      assert.ok(dbSpan, "DB INSERT span (postgresql) must exist in Tempo");

      assert.ok(
        isDescendant(allSpans, dbSpan.parentSpanId, httpSpan.spanId),
        "DB INSERT span must be a descendant of the HTTP server span"
      );

      await verifyAutologInLoki(traceId);
    }
  );

  // ── Subtest 3: GET /items → Tempo trace with DB SELECT ancestry ──────────────
  await t.test(
    "GET /items: HTTP server span and DB SELECT ancestry in Tempo",
    async () => {
      const getRes = await axios.get(`${appUrl}/items`);
      assert.strictEqual(getRes.status, 200, "GET /items must return 200");
      console.log(`  Fetched ${getRes.data?.length ?? 0} items`);

      await sleep(5000);

      const { trace, traceId } = await getTraceByHttpOperation("GET", "/items");
      const allSpans = collectSpans(trace);

      const httpSpan = allSpans.find(
        (s) => s.name === "GET /items" && s.kind === "SPAN_KIND_SERVER"
      );
      assert.ok(httpSpan, "HTTP server span (GET /items) must exist in Tempo");

      const dbSpan = allSpans.find((s) => {
        const sys = getAttr(s, "db.system.name") ?? getAttr(s, "db.system");
        const op = getAttr(s, "db.operation.name") ?? getAttr(s, "db.operation");
        return sys === "postgresql" && op === "SELECT";
      });
      assert.ok(dbSpan, "DB SELECT span (postgresql) must exist in Tempo");

      assert.ok(
        isDescendant(allSpans, dbSpan.parentSpanId, httpSpan.spanId),
        "DB SELECT span must be a descendant of the HTTP server span"
      );

      await verifyAutologInLoki(traceId);
    }
  );

  await appContainer.stop();
  await postgresContainer.stop();
  await network.stop();
});
