package main

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"time"

	"github.com/gofiber/contrib/v3/swaggo"
	"github.com/gofiber/fiber/v3"
	"github.com/joho/godotenv"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"

	_ "go-fiber-app/docs"
)

// Item represents a database entity.
type Item struct {
	ID        int64     `bun:",pk,autoincrement" json:"id"`
	Title     string    `bun:",notnull" json:"title"`
	CreatedAt time.Time `bun:",default:current_timestamp" json:"created_at"`
}

// IDParam is used to parse the item ID from route parameters.
type IDParam struct {
	ID int64 `uri:"id"`
}

type App struct {
	db *bun.DB
}

// @title Go Fiber v3 API
// @version 1.0
// @description A basic Go Fiber v3 API with Bun Postgres and Zerolog.
// @host localhost:8080
// @BasePath /
func main() {
	// Initialize zerolog
	zerolog.TimeFieldFormat = zerolog.TimeFormatUnix
	log.Logger = log.Output(zerolog.ConsoleWriter{Out: os.Stderr})

	// Load configuration from .env file
	if err := godotenv.Load(); err != nil {
		log.Info().Msg(".env file not found, loading configurations from environment variables")
	}

	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres:mythical@localhost:5432/postgres?sslmode=disable"
	}

	log.Info().Msg("Connecting to database...")
	sqldb := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dsn)))
	db := bun.NewDB(sqldb, pgdialect.New())

	// Wait for DB to be ready
	var err error
	for i := 0; i < 10; i++ {
		err = db.Ping()
		if err == nil {
			break
		}
		log.Warn().Err(err).Msg("Database not ready, retrying in 2 seconds...")
		time.Sleep(2 * time.Second)
	}
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to connect to database")
	}
	log.Info().Msg("Connected to database successfully")

	// Create tables if not exists
	ctx := context.Background()
	_, err = db.NewCreateTable().Model((*Item)(nil)).IfNotExists().Exec(ctx)
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to migrate/create table")
	}

	a := &App{db: db}
	app := fiber.New()

	// Logger middleware using Zerolog
	app.Use(func(c fiber.Ctx) error {
		start := time.Now()
		err := c.Next()
		duration := time.Since(start)

		event := log.Info()
		if err != nil {
			event = log.Error().Err(err)
		}

		event.
			Str("method", c.Method()).
			Str("path", c.Path()).
			Int("status", c.Response().StatusCode()).
			Dur("duration", duration).
			Msg("Request processed")

		return err
	})

	// Routes
	app.Get("/health", a.handleHealth)
	app.Post("/items", a.handleCreateItem)
	app.Get("/items", a.handleListItems)
	app.Get("/items/:id", a.handleGetItem)
	app.Put("/items/:id", a.handleUpdateItem)
	app.Delete("/items/:id", a.handleDeleteItem)

	// Swagger route
	app.Get("/swagger/*", swaggo.HandlerDefault)

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	log.Info().Str("port", port).Msg("Starting Go Fiber server...")
	if err := app.Listen(":" + port); err != nil {
		log.Fatal().Err(err).Msg("Server failed to start")
	}
}

// handleHealth godoc
// @Summary Database & Application health check
// @Description Checks if the application is healthy and database is connected.
// @Tags system
// @Produce json
// @Success 200 {object} map[string]interface{}
// @Failure 503 {object} map[string]interface{}
// @Router /health [get]
func (a *App) handleHealth(c fiber.Ctx) error {
	ctx, cancel := context.WithTimeout(c.Context(), 2*time.Second)
	defer cancel()

	dbStatus := "healthy"
	if err := a.db.PingContext(ctx); err != nil {
		log.Error().Err(err).Msg("Health check database ping failed")
		dbStatus = "unhealthy"
		c.Status(fiber.StatusServiceUnavailable)
	}

	log.Info().Str("database_status", dbStatus).Msg("Health check completed")

	return c.JSON(fiber.Map{
		"status": "healthy",
		"deps": fiber.Map{
			"postgres": dbStatus,
		},
	})
}

// handleCreateItem godoc
// @Summary Create a new item
// @Description Add a new item to the database.
// @Tags items
// @Accept json
// @Produce json
// @Param item body Item true "Item to create"
// @Success 201 {object} Item
// @Failure 400 {object} map[string]string
// @Failure 500 {object} map[string]string
// @Router /items [post]
func (a *App) handleCreateItem(c fiber.Ctx) error {
	var item Item
	if err := c.Bind().Body(&item); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid payload"})
	}

	if item.Title == "" {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "title is required"})
	}

	item.CreatedAt = time.Now()
	_, err := a.db.NewInsert().Model(&item).Exec(c.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to insert item")
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to save item"})
	}

	return c.Status(fiber.StatusCreated).JSON(item)
}

// handleListItems godoc
// @Summary Retrieve list of items
// @Description Get all items stored in the database.
// @Tags items
// @Produce json
// @Success 200 {array} Item
// @Failure 500 {object} map[string]string
// @Router /items [get]
func (a *App) handleListItems(c fiber.Ctx) error {
	var items []Item
	err := a.db.NewSelect().Model(&items).Order("id ASC").Scan(c.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to list items")
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to list items"})
	}

	return c.JSON(items)
}

// handleGetItem godoc
// @Summary Get an item by ID
// @Description Retrieve a single item by its ID.
// @Tags items
// @Produce json
// @Param id path int true "Item ID"
// @Success 200 {object} Item
// @Failure 400 {object} map[string]string
// @Failure 404 {object} map[string]string
// @Failure 500 {object} map[string]string
// @Router /items/{id} [get]
func (a *App) handleGetItem(c fiber.Ctx) error {
	var params IDParam
	if err := c.Bind().URI(&params); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid ID"})
	}

	var item Item
	err := a.db.NewSelect().Model(&item).Where("id = ?", params.ID).Scan(c.Context())
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "item not found"})
		}
		log.Error().Err(err).Msg("Failed to get item")
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to get item"})
	}

	return c.JSON(item)
}

// handleUpdateItem godoc
// @Summary Update an item by ID
// @Description Modify an existing item's title by its ID.
// @Tags items
// @Accept json
// @Produce json
// @Param id path int true "Item ID"
// @Param item body Item true "Updated item content"
// @Success 200 {object} Item
// @Failure 400 {object} map[string]string
// @Failure 404 {object} map[string]string
// @Failure 500 {object} map[string]string
// @Router /items/{id} [put]
func (a *App) handleUpdateItem(c fiber.Ctx) error {
	var params IDParam
	if err := c.Bind().URI(&params); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid ID"})
	}

	var item Item
	if err := c.Bind().Body(&item); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid payload"})
	}

	if item.Title == "" {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "title is required"})
	}

	item.ID = params.ID
	res, err := a.db.NewUpdate().Model(&item).Column("title").Where("id = ?", params.ID).Exec(c.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to update item")
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to update item"})
	}

	rows, _ := res.RowsAffected()
	if rows == 0 {
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "item not found"})
	}

	return c.JSON(item)
}

// handleDeleteItem godoc
// @Summary Delete an item by ID
// @Description Remove an item from the database by its ID.
// @Tags items
// @Param id path int true "Item ID"
// @Success 204 "No Content"
// @Failure 400 {object} map[string]string
// @Failure 404 {object} map[string]string
// @Failure 500 {object} map[string]string
// @Router /items/{id} [delete]
func (a *App) handleDeleteItem(c fiber.Ctx) error {
	var params IDParam
	if err := c.Bind().URI(&params); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid ID"})
	}

	res, err := a.db.NewDelete().Model((*Item)(nil)).Where("id = ?", params.ID).Exec(c.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to delete item")
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to delete item"})
	}

	rows, _ := res.RowsAffected()
	if rows == 0 {
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "item not found"})
	}

	return c.SendStatus(fiber.StatusNoContent)
}
