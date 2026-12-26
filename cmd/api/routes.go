package main

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/reggae-krk/payflow/internal/app"
	"github.com/reggae-krk/payflow/internal/auth"
	"github.com/reggae-krk/payflow/internal/config"
	"github.com/reggae-krk/payflow/internal/users"
	"github.com/reggae-krk/payflow/internal/wallet"
)

func SetupRouter(ctx context.Context, timeoutCfg config.TimeoutConfig, rateLimiterCfg config.RateLimiterConfig, userHandler users.UserHandler, accountHandler wallet.AccountHandler, registrationHandler app.RegistrationHandler, healthHandler gin.HandlerFunc) *gin.Engine {
	server := gin.Default()
	_ = server.SetTrustedProxies(nil) // nil cannot fail

	// Liveness: only says that the process answers. It must not check the database,
	// or a database outage would make Kubernetes restart every API pod.
	server.GET("/live", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})
	// Readiness: pings the database.
	server.GET("/health", timeoutMiddleware(timeoutCfg.Health), healthHandler)

	registerRoutes(ctx, server, timeoutCfg, rateLimiterCfg, userHandler, accountHandler, registrationHandler)

	return server
}

func registerRoutes(ctx context.Context, server *gin.Engine, timeoutCfg config.TimeoutConfig, rateLimiterCfg config.RateLimiterConfig, usersHandler users.UserHandler, accountHandler wallet.AccountHandler, registrationHandler app.RegistrationHandler) {

	regLogGroup := server.Group("/")
	regLogGroup.Use(timeoutMiddleware(timeoutCfg.LogReg))
	regLogGroup.Use(RateLimiter(ctx, rateLimiterCfg))

	regLogGroup.POST("/register", registrationHandler.Register)
	regLogGroup.POST("/login", usersHandler.Login)

	authGroup := server.Group("/")
	authGroup.Use(timeoutMiddleware(timeoutCfg.Request), auth.RequireAuth)

	authGroup.GET("/accounts/:accountId/balance", accountHandler.GetBalance)
	authGroup.POST("/accounts/:accountId/deposit", accountHandler.Deposit)
	authGroup.POST("/accounts/:accountId/withdraw", accountHandler.Withdraw)
	authGroup.POST("/accounts/:accountId/transfer", accountHandler.Transfer)
	authGroup.GET("/accounts/:accountId/history", accountHandler.GetHistory)
}

func timeoutMiddleware(timeout time.Duration) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), timeout)
		defer cancel()

		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}
