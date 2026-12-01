package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"
)

func TestIntegration(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("Skipping integration test; DATABASE_URL is not set")
	}

	// Initialize DB
	sqldb := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dsn)))
	db := bun.NewDB(sqldb, pgdialect.New())
	defer db.Close()

	ctx := context.Background()
	// Clean table if exists
	_, _ = db.NewDropTable().Model((*Item)(nil)).IfExists().Exec(ctx)
	_, err := db.NewCreateTable().Model((*Item)(nil)).IfNotExists().Exec(ctx)
	if err != nil {
		t.Fatalf("failed to create table: %v", err)
	}

	a := &App{db: db}
	app := fiber.New()

	app.Get("/health", a.handleHealth)
	app.Post("/items", a.handleCreateItem)
	app.Get("/items", a.handleListItems)
	app.Get("/items/:id", a.handleGetItem)
	app.Put("/items/:id", a.handleUpdateItem)
	app.Delete("/items/:id", a.handleDeleteItem)

	// 1. Test /health
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("Failed to test /health: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("Expected health check status 200, got %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	var healthResp map[string]interface{}
	if err := json.Unmarshal(body, &healthResp); err != nil {
		t.Fatalf("Failed to decode health body: %v", err)
	}
	if healthResp["status"] != "healthy" {
		t.Errorf("Expected health status 'healthy', got %v", healthResp["status"])
	}

	// 2. Test POST /items (Create)
	itemPayload := map[string]string{"title": "Test Item"}
	jsonPayload, _ := json.Marshal(itemPayload)
	req = httptest.NewRequest(http.MethodPost, "/items", bytes.NewBuffer(jsonPayload))
	req.Header.Set("Content-Type", "application/json")
	resp, err = app.Test(req)
	if err != nil {
		t.Fatalf("Failed to test POST /items: %v", err)
	}
	if resp.StatusCode != http.StatusCreated {
		t.Errorf("Expected POST status 201, got %d", resp.StatusCode)
	}
	body, _ = io.ReadAll(resp.Body)
	var createdItem Item
	if err := json.Unmarshal(body, &createdItem); err != nil {
		t.Fatalf("Failed to decode created item: %v", err)
	}
	if createdItem.Title != "Test Item" || createdItem.ID == 0 {
		t.Errorf("Unexpected created item values: %+v", createdItem)
	}

	// 3. Test GET /items (List)
	req = httptest.NewRequest(http.MethodGet, "/items", nil)
	resp, err = app.Test(req)
	if err != nil {
		t.Fatalf("Failed to test GET /items: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("Expected GET items status 200, got %d", resp.StatusCode)
	}
	body, _ = io.ReadAll(resp.Body)
	var itemList []Item
	if err := json.Unmarshal(body, &itemList); err != nil {
		t.Fatalf("Failed to decode item list: %v", err)
	}
	if len(itemList) != 1 || itemList[0].ID != createdItem.ID {
		t.Errorf("Expected item list to contain 1 item with ID %d, got %+v", createdItem.ID, itemList)
	}

	// 4. Test GET /items/:id (Get)
	req = httptest.NewRequest(http.MethodGet, "/items/1", nil)
	resp, err = app.Test(req)
	if err != nil {
		t.Fatalf("Failed to test GET /items/1: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("Expected GET item status 200, got %d", resp.StatusCode)
	}

	// 5. Test PUT /items/:id (Update)
	updatePayload := map[string]string{"title": "Updated Test Item"}
	jsonUpdatePayload, _ := json.Marshal(updatePayload)
	req = httptest.NewRequest(http.MethodPut, "/items/1", bytes.NewBuffer(jsonUpdatePayload))
	req.Header.Set("Content-Type", "application/json")
	resp, err = app.Test(req)
	if err != nil {
		t.Fatalf("Failed to test PUT /items/1: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("Expected PUT status 200, got %d", resp.StatusCode)
	}
	body, _ = io.ReadAll(resp.Body)
	var updatedItem Item
	if err := json.Unmarshal(body, &updatedItem); err != nil {
		t.Fatalf("Failed to decode updated item: %v", err)
	}
	if updatedItem.Title != "Updated Test Item" {
		t.Errorf("Expected updated title 'Updated Test Item', got '%s'", updatedItem.Title)
	}

	// 6. Test DELETE /items/:id (Delete)
	req = httptest.NewRequest(http.MethodDelete, "/items/1", nil)
	resp, err = app.Test(req)
	if err != nil {
		t.Fatalf("Failed to test DELETE /items/1: %v", err)
	}
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("Expected DELETE status 204, got %d", resp.StatusCode)
	}

	// Verify it's gone
	req = httptest.NewRequest(http.MethodGet, "/items/1", nil)
	resp, err = app.Test(req)
	if err != nil {
		t.Fatalf("Failed to test GET /items/1 after delete: %v", err)
	}
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("Expected GET deleted item status 404, got %d", resp.StatusCode)
	}
}
