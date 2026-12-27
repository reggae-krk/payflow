package users

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

const (
	testEmail     = "test@example.com"
	rightPassword = "StrongP@ss1"
	wrongPassword = "WrongP@ss1"
)

func newTestLimiter(t *testing.T) *LoginLimiter {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	return NewLoginLimiter(ctx, 10, time.Minute, time.Minute)
}

// passwordService knows one account. dbErr simulates a database that is down.
type passwordService struct {
	checked atomic.Int32
	dbErr   error
}

func (s *passwordService) Register(context.Context, string, string) (*User, error) {
	return nil, errors.New("not used")
}

func (s *passwordService) Login(_ context.Context, email, password string) (*User, error) {
	if s.dbErr != nil {
		return nil, s.dbErr
	}
	s.checked.Add(1)
	time.Sleep(50 * time.Millisecond) // bcrypt is slow; this is fake time in synctest
	if email == testEmail && password == rightPassword {
		return &User{Id: 1, Email: email}, nil
	}
	return nil, ErrInvalidCredentials
}

func login(h *handler, email, password string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := `{"email": "` + email + `", "password": "` + password + `"}`
	c.Request = httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(body))
	h.Login(c)
	return rec
}

func failTimes(t *testing.T, h *handler, email string, n int) {
	t.Helper()
	for i := range n {
		assert.Equal(t, http.StatusUnauthorized, login(h, email, wrongPassword).Code, "attempt %d", i+1)
	}
}

func TestLoginLimitBlocksAlsoTheRightPassword(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHandler(&passwordService{}, newTestLimiter(t))
		failTimes(t, h, testEmail, 10)

		rec := login(h, testEmail, rightPassword)

		assert.Equal(t, http.StatusTooManyRequests, rec.Code)
		assert.Equal(t, "60", rec.Header().Get("Retry-After"))
	})
}

func TestLoginLimitGivesOneAttemptPerInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHandler(&passwordService{}, newTestLimiter(t))
		failTimes(t, h, testEmail, 10)

		time.Sleep(time.Minute)

		failTimes(t, h, testEmail, 1)
		assert.Equal(t, http.StatusTooManyRequests, login(h, testEmail, wrongPassword).Code)
	})
}

func TestLoginLimitIsClearedBySuccessfulLogin(t *testing.T) {
	t.Setenv("JWT_SECRET", "test-pass")
	synctest.Test(t, func(t *testing.T) {
		h := NewHandler(&passwordService{}, newTestLimiter(t))
		failTimes(t, h, testEmail, 9)

		assert.Equal(t, http.StatusOK, login(h, testEmail, rightPassword).Code)

		failTimes(t, h, testEmail, 10)
		assert.Equal(t, http.StatusTooManyRequests, login(h, testEmail, wrongPassword).Code)
	})
}

func TestLoginLimitCountsEachEmailSeparately(t *testing.T) {
	t.Setenv("JWT_SECRET", "test-pass")
	synctest.Test(t, func(t *testing.T) {
		h := NewHandler(&passwordService{}, newTestLimiter(t))
		failTimes(t, h, "other@example.com", 10)

		assert.Equal(t, http.StatusOK, login(h, testEmail, rightPassword).Code)
	})
}

func TestLoginLimitSameAnswerForUnknownEmail(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHandler(&passwordService{}, newTestLimiter(t))
		failTimes(t, h, testEmail, 10)
		failTimes(t, h, "nobody@example.com", 10)

		known := login(h, testEmail, wrongPassword)
		unknown := login(h, "nobody@example.com", wrongPassword)

		assert.Equal(t, http.StatusTooManyRequests, unknown.Code)
		assert.Equal(t, known.Code, unknown.Code)
		assert.Equal(t, known.Body.String(), unknown.Body.String())
	})
}

func TestLoginLimitHoldsForParallelGuesses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc := &passwordService{}
		h := NewHandler(svc, newTestLimiter(t))

		var wg sync.WaitGroup
		for range 100 {
			wg.Go(func() { login(h, testEmail, wrongPassword) })
		}
		wg.Wait()

		assert.EqualValues(t, 10, svc.checked.Load(), "passwords checked")
	})
}

func TestLoginDatabaseErrorIsNotAWrongPassword(t *testing.T) {
	t.Setenv("JWT_SECRET", "test-pass")
	synctest.Test(t, func(t *testing.T) {
		svc := &passwordService{dbErr: errors.New("dial tcp 10.0.0.5:5432: connection refused")}
		h := NewHandler(svc, newTestLimiter(t))

		for range 20 {
			rec := login(h, testEmail, rightPassword)
			assert.Equal(t, http.StatusInternalServerError, rec.Code)
			assert.JSONEq(t, `{"error": "internal server error"}`, rec.Body.String())
		}

		svc.dbErr = nil
		assert.Equal(t, http.StatusOK, login(h, testEmail, rightPassword).Code)
	})
}

func TestLoginLimiterJanitorRemovesOnlyFullBuckets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newTestLimiter(t)
		size := func() int {
			l.mu.Lock()
			defer l.mu.Unlock()
			return len(l.buckets)
		}
		l.Take("one-failure@example.com")
		for range 10 {
			l.Take("blocked@example.com")
		}

		time.Sleep(90 * time.Second)
		assert.Equal(t, 1, size(), "only the blocked email stays")

		time.Sleep(10 * time.Minute)
		assert.Equal(t, 0, size())
	})
}

func TestLoginLimiterDoesNotCollectAttemptsOverTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		// The cleanup runs rarely, so it cannot remove the bucket during this test.
		l := NewLoginLimiter(ctx, 10, time.Minute, 24*time.Hour)
		l.Take(testEmail)

		time.Sleep(time.Hour)

		allowed := 0
		for range 100 {
			if _, ok := l.Take(testEmail); ok {
				allowed++
			}
		}
		assert.Equal(t, 10, allowed)
	})
}
