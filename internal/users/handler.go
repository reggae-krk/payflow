package users

import (
	"errors"
	"log"
	"math"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/reggae-krk/payflow/internal/auth"
)

type UserHandler interface {
	Login(c *gin.Context)
}

type handler struct {
	service UserService
	limiter *LoginLimiter
}

func NewHandler(service UserService, limiter *LoginLimiter) *handler {
	return &handler{service: service, limiter: limiter}
}

type loginRequest struct {
	Email    string `json:"email" binding:"required,email"`
	Password string `json:"password" binding:"required,min=8"`
}

func (h *handler) Login(c *gin.Context) {
	var req loginRequest

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// The answer is the same for emails without an account, so it does not show who has one.
	if wait, ok := h.limiter.Take(req.Email); !ok {
		c.Header("Retry-After", strconv.Itoa(max(1, int(math.Ceil(wait.Seconds())))))
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "too many failed login attempts, try again later"})
		return
	}

	user, err := h.service.Login(c.Request.Context(), req.Email, req.Password)

	if errors.Is(err, ErrInvalidCredentials) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": err.Error()})
		return
	}
	if err != nil {
		h.limiter.GiveBack(req.Email) // our fault, not a wrong password
		log.Printf("login: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}
	h.limiter.Reset(req.Email)

	token, err := auth.GenerateToken(user.Id)

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message": "User was successfully logged in",
		"email":   user.Email,
		"token":   token,
	})
}
