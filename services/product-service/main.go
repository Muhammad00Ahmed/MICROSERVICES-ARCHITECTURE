package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

type Product struct {
	ID          string    `json:"id" bson:"_id,omitempty"`
	Name        string    `json:"name" bson:"name"`
	Description string    `json:"description" bson:"description"`
	Price       float64   `json:"price" bson:"price"`
	Stock       int       `json:"stock" bson:"stock"`
	Category    string    `json:"category" bson:"category"`
	CreatedAt   time.Time `json:"created_at" bson:"created_at"`
	UpdatedAt   time.Time `json:"updated_at" bson:"updated_at"`
}

type ProductService struct {
	db    *mongo.Collection
	cache *redis.Client
	ctx   context.Context
}

func NewProductService(mongoURI, redisURI string) (*ProductService, error) {
	ctx := context.Background()

	// MongoDB connection
	clientOptions := options.Client().ApplyURI(mongoURI)
	mongoClient, err := mongo.Connect(ctx, clientOptions)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to MongoDB: %w", err)
	}

	// Ping MongoDB
	if err := mongoClient.Ping(ctx, nil); err != nil {
		return nil, fmt.Errorf("failed to ping MongoDB: %w", err)
	}

	// Redis connection
	redisClient := redis.NewClient(&redis.Options{
		Addr: redisURI,
		DB:   0,
	})

	// Ping Redis
	if _, err := redisClient.Ping(ctx).Result(); err != nil {
		return nil, fmt.Errorf("failed to connect to Redis: %w", err)
	}

	db := mongoClient.Database("microservices").Collection("products")

	return &ProductService{
		db:    db,
		cache: redisClient,
		ctx:   ctx,
	}, nil
}

func (ps *ProductService) GetProduct(c *gin.Context) {
	id := c.Param("id")

	// Try cache first
	cacheKey := fmt.Sprintf("product:%s", id)
	cached, err := ps.cache.Get(ps.ctx, cacheKey).Result()
	if err == nil {
		var product Product
		if err := json.Unmarshal([]byte(cached), &product); err == nil {
			c.JSON(http.StatusOK, gin.H{
				"success": true,
				"data":    product,
				"cached":  true,
			})
			return
		}
	}

	// Fetch from database
	var product Product
	err = ps.db.FindOne(ps.ctx, map[string]string{"_id": id}).Decode(&product)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{
			"success": false,
			"error":   "Product not found",
		})
		return
	}

	// Cache the result
	productJSON, _ := json.Marshal(product)
	ps.cache.Set(ps.ctx, cacheKey, productJSON, 5*time.Minute)

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    product,
		"cached":  false,
	})
}

func (ps *ProductService) CreateProduct(c *gin.Context) {
	var product Product
	if err := c.ShouldBindJSON(&product); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   err.Error(),
		})
		return
	}

	product.CreatedAt = time.Now()
	product.UpdatedAt = time.Now()

	result, err := ps.db.InsertOne(ps.ctx, product)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "Failed to create product",
		})
		return
	}

	product.ID = result.InsertedID.(string)

	c.JSON(http.StatusCreated, gin.H{
		"success": true,
		"data":    product,
	})
}

func (ps *ProductService) UpdateProduct(c *gin.Context) {
	id := c.Param("id")

	var updates map[string]interface{}
	if err := c.ShouldBindJSON(&updates); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   err.Error(),
		})
		return
	}

	updates["updated_at"] = time.Now()

	_, err := ps.db.UpdateOne(
		ps.ctx,
		map[string]string{"_id": id},
		map[string]interface{}{"$set": updates},
	)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "Failed to update product",
		})
		return
	}

	// Invalidate cache
	cacheKey := fmt.Sprintf("product:%s", id)
	ps.cache.Del(ps.ctx, cacheKey)

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "Product updated successfully",
	})
}

func (ps *ProductService) DeleteProduct(c *gin.Context) {
	id := c.Param("id")

	_, err := ps.db.DeleteOne(ps.ctx, map[string]string{"_id": id})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "Failed to delete product",
		})
		return
	}

	// Invalidate cache
	cacheKey := fmt.Sprintf("product:%s", id)
	ps.cache.Del(ps.ctx, cacheKey)

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "Product deleted successfully",
	})
}

func main() {
	// Get environment variables
	mongoURI := os.Getenv("MONGO_URI")
	if mongoURI == "" {
		mongoURI = "mongodb://localhost:27017"
	}

	redisURI := os.Getenv("REDIS_URI")
	if redisURI == "" {
		redisURI = "localhost:6379"
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "3002"
	}

	// Initialize service
	productService, err := NewProductService(mongoURI, redisURI)
	if err != nil {
		log.Fatalf("Failed to initialize product service: %v", err)
	}

	// Setup Gin router
	gin.SetMode(gin.ReleaseMode)
	router := gin.Default()

	// Health check
	router.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"status":  "healthy",
			"service": "product-service",
			"time":    time.Now().Format(time.RFC3339),
		})
	})

	// API routes
	v1 := router.Group("/api/v1")
	{
		products := v1.Group("/products")
		{
			products.GET("/:id", productService.GetProduct)
			products.POST("", productService.CreateProduct)
			products.PUT("/:id", productService.UpdateProduct)
			products.DELETE("/:id", productService.DeleteProduct)
		}
	}

	// Start server
	srv := &http.Server{
		Addr:    ":" + port,
		Handler: router,
	}

	// Graceful shutdown
	go func() {
		log.Printf("🚀 Product Service starting on port %s", port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Failed to start server: %v", err)
		}
	}()

	// Wait for interrupt signal
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	log.Println("Shutting down server...")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := srv.Shutdown(ctx); err != nil {
		log.Fatal("Server forced to shutdown:", err)
	}

	log.Println("Server exited")
}