package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/reggae-krk/payflow/internal/config"
	"github.com/stretchr/testify/require"
)

// The tests run inside synctest: time is fake, so waiting 12 s costs nothing.

func strictLimiterCfg() config.RateLimiterConfig {
	return config.RateLimiterConfig{
		Interval:    12 * time.Second,
		Burst:       5,
		CleanupTime: time.Minute,
		IdleTTL:     3 * time.Minute,
	}
}

func limitedRouter(ctx context.Context) *gin.Engine {
	return SetupRouter(ctx, getTimeoutCfg(), strictLimiterCfg(), &fakeUserHandler{}, &fakeAccountHandler{}, &fakeRegistrationHandler{}, fakeHealthHandler)
}

func sendFrom(router http.Handler, method, path, ip, forwardedFor string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(`{}`))
	req.RemoteAddr = ip + ":1234"
	if forwardedFor != "" {
		req.Header.Set("X-Forwarded-For", forwardedFor)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func useBurst(t *testing.T, router http.Handler, ip string) {
	t.Helper()
	for i := range 5 {
		rec := sendFrom(router, http.MethodPost, "/login", ip, "")
		require.NotEqual(t, http.StatusTooManyRequests, rec.Code, "request %d is within the burst", i+1)
	}
}

func TestRateLimiterBlocksRequestAfterBurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		router := limitedRouter(t.Context())
		useBurst(t, router, "192.0.2.1")

		rec := sendFrom(router, http.MethodPost, "/login", "192.0.2.1", "")

		require.Equal(t, http.StatusTooManyRequests, rec.Code)
		require.Equal(t, "12", rec.Header().Get("Retry-After"))
		require.JSONEq(t, `{"error":"rate limit exceeded"}`, rec.Body.String())
	})
}

func TestRateLimiterCountsEachIPSeparately(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		router := limitedRouter(t.Context())
		useBurst(t, router, "192.0.2.1")
		require.Equal(t, http.StatusTooManyRequests, sendFrom(router, http.MethodPost, "/login", "192.0.2.1", "").Code)

		useBurst(t, router, "192.0.2.2")
	})
}

func TestRateLimiterIgnoresForwardedForHeader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		router := limitedRouter(t.Context())
		useBurst(t, router, "192.0.2.1")

		for i := range 3 {
			rec := sendFrom(router, http.MethodPost, "/login", "192.0.2.1", "203.0.113."+strconv.Itoa(i+1))
			require.Equal(t, http.StatusTooManyRequests, rec.Code, "a fake X-Forwarded-For must not give a new limit")
		}
	})
}

func TestRateLimiterCoversLoginAndRegisterOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		router := limitedRouter(t.Context())
		useBurst(t, router, "192.0.2.1")

		require.Equal(t, http.StatusTooManyRequests, sendFrom(router, http.MethodPost, "/register", "192.0.2.1", "").Code, "register shares the limit with login")
		require.Equal(t, http.StatusOK, sendFrom(router, http.MethodGet, "/health", "192.0.2.1", "").Code)
		require.Equal(t, http.StatusUnauthorized, sendFrom(router, http.MethodGet, "/accounts/1/balance", "192.0.2.1", "").Code)
	})
}

func TestRateLimiterRefillsOneRequestPerInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		router := limitedRouter(t.Context())
		useBurst(t, router, "192.0.2.1")
		// Rejected requests must not use up future tokens.
		for range 10 {
			require.Equal(t, http.StatusTooManyRequests, sendFrom(router, http.MethodPost, "/login", "192.0.2.1", "").Code)
		}

		time.Sleep(12 * time.Second)

		require.NotEqual(t, http.StatusTooManyRequests, sendFrom(router, http.MethodPost, "/login", "192.0.2.1", "").Code)
		require.Equal(t, http.StatusTooManyRequests, sendFrom(router, http.MethodPost, "/login", "192.0.2.1", "").Code)
	})
}

func TestRateLimiterParallelRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Own handler: the shared fakes store data from each request, which is a race in parallel.
		router := gin.New()
		router.POST("/login", RateLimiter(t.Context(), strictLimiterCfg()), func(c *gin.Context) {
			c.Status(http.StatusOK)
		})
		codes := make([]int, 50)

		var wg sync.WaitGroup
		for i := range codes {
			wg.Go(func() {
				codes[i] = sendFrom(router, http.MethodPost, "/login", "192.0.2.1", "").Code
			})
		}
		wg.Wait()

		allowed := 0
		for _, code := range codes {
			if code == http.StatusOK {
				allowed++
			}
		}
		require.Equal(t, 5, allowed)

		// The 45 rejected requests must not make the client wait longer than one interval.
		rec := sendFrom(router, http.MethodPost, "/login", "192.0.2.1", "")
		require.Equal(t, "12", rec.Header().Get("Retry-After"))
		time.Sleep(12 * time.Second)
		require.Equal(t, http.StatusOK, sendFrom(router, http.MethodPost, "/login", "192.0.2.1", "").Code)
	})
}

func TestRateLimiterJanitorRemovesOnlyIdleIPs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// When the test ends, its context is cancelled. If the janitor did not stop then,
		// synctest would fail the test because of the goroutine left behind.
		v := visitors{visitors: make(map[string]*entry), config: strictLimiterCfg()}
		go v.janitor(t.Context())

		v.getVisitor("idle")
		v.getVisitor("active")
		time.Sleep(2 * time.Minute)
		v.getVisitor("active")
		time.Sleep(2*time.Minute + time.Second)

		v.mu.Lock()
		defer v.mu.Unlock()
		require.NotContains(t, v.visitors, "idle")
		require.Contains(t, v.visitors, "active")
	})
}
