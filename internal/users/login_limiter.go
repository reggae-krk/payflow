package users

import (
	"context"
	"crypto/sha256"
	"sync"
	"time"
)

// LoginLimiter limits failed logins per email, so many IPs cannot guess one password together.
// Each email has a token bucket: limit attempts at once, then one more every interval.
type LoginLimiter struct {
	mu       sync.Mutex
	buckets  map[emailKey]*bucket
	limit    float64
	interval time.Duration
}

// emailKey is a hash, so a very long email does not take more memory.
type emailKey [sha256.Size]byte

type bucket struct {
	tokens  float64
	updated time.Time
}

// NewLoginLimiter starts a cleanup goroutine that stops when ctx is cancelled.
func NewLoginLimiter(ctx context.Context, limit int32, interval, cleanup time.Duration) *LoginLimiter {
	l := &LoginLimiter{
		buckets:  make(map[emailKey]*bucket),
		limit:    float64(limit),
		interval: interval,
	}
	go l.janitor(ctx, cleanup)
	return l
}

// Take uses one attempt. Call it before the password check: counting only after a failure
// would let many parallel guesses through. When no attempt is left, it returns the wait time.
func (l *LoginLimiter) Take(email string) (wait time.Duration, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	key := emailKey(sha256.Sum256([]byte(email)))
	b, exists := l.buckets[key]
	if !exists {
		b = &bucket{tokens: l.limit, updated: time.Now()}
		l.buckets[key] = b
	}

	l.refill(b)
	if b.tokens < 1 {
		return time.Duration((1 - b.tokens) * float64(l.interval)), false
	}
	b.tokens--
	return 0, true
}

// Reset forgets the failed attempts. Call it after a successful login.
func (l *LoginLimiter) Reset(email string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.buckets, sha256.Sum256([]byte(email)))
}

// GiveBack returns an attempt when the password was not checked, for example when the database is down.
func (l *LoginLimiter) GiveBack(email string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if b, exists := l.buckets[sha256.Sum256([]byte(email))]; exists {
		b.tokens = min(l.limit, b.tokens+1)
	}
}

func (l *LoginLimiter) refill(b *bucket) {
	now := time.Now()
	b.tokens = min(l.limit, b.tokens+float64(now.Sub(b.updated))/float64(l.interval))
	b.updated = now
}

// janitor removes full buckets: they say the same as no bucket at all.
func (l *LoginLimiter) janitor(ctx context.Context, cleanup time.Duration) {
	ticker := time.NewTicker(cleanup)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			l.mu.Lock()
			for key, b := range l.buckets {
				l.refill(b)
				if b.tokens >= l.limit {
					delete(l.buckets, key)
				}
			}
			l.mu.Unlock()
		}
	}
}
