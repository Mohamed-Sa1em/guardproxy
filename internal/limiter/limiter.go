// Package limiter implements a per-key token-bucket rate limiter.
//
// Each key (for example a client IP) owns a bucket holding up to Burst tokens.
// Tokens refill continuously at Rate tokens per second. A request consumes one
// token; if none is available the request is rejected and the caller is told how
// long to wait. Buckets are stored in sharded maps so concurrent requests from
// different clients rarely contend on the same lock.
package limiter

import (
	"hash/fnv"
	"math"
	"sync"
	"time"
)

const numShards = 64

// Clock abstracts time so tests can control it.
type Clock func() time.Time

// Config configures a Limiter.
type Config struct {
	Rate  float64       // tokens added per second; must be > 0
	Burst float64       // bucket capacity; must be >= 1
	TTL   time.Duration // idle buckets older than this are removed by Sweep
	Now   Clock         // defaults to time.Now
}

// Result is the outcome of an Allow call.
type Result struct {
	Allowed    bool
	Remaining  float64       // tokens left after this call
	RetryAfter time.Duration // zero if allowed
}

type bucket struct {
	tokens float64
	last   time.Time
}

type shard struct {
	mu      sync.Mutex
	buckets map[string]*bucket
}

// Limiter is safe for concurrent use.
type Limiter struct {
	cfg    Config
	shards [numShards]shard
}

// New returns a Limiter. Invalid values are replaced with safe defaults.
func New(cfg Config) *Limiter {
	if cfg.Rate <= 0 {
		cfg.Rate = 1
	}
	if cfg.Burst < 1 {
		cfg.Burst = 1
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	l := &Limiter{cfg: cfg}
	for i := range l.shards {
		l.shards[i].buckets = make(map[string]*bucket)
	}
	return l
}

func (l *Limiter) shardFor(key string) *shard {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	return &l.shards[h.Sum32()%numShards]
}

// Allow consumes one token for key if available.
func (l *Limiter) Allow(key string) Result {
	now := l.cfg.Now()
	s := l.shardFor(key)

	s.mu.Lock()
	defer s.mu.Unlock()

	b, ok := s.buckets[key]
	if !ok {
		b = &bucket{tokens: l.cfg.Burst, last: now}
		s.buckets[key] = b
	} else if elapsed := now.Sub(b.last); elapsed > 0 {
		// Refill, capped at Burst. A clock that goes backwards is ignored.
		b.tokens = math.Min(l.cfg.Burst, b.tokens+elapsed.Seconds()*l.cfg.Rate)
		b.last = now
	}

	if b.tokens >= 1 {
		b.tokens--
		return Result{Allowed: true, Remaining: b.tokens}
	}

	missing := 1 - b.tokens
	wait := time.Duration(missing / l.cfg.Rate * float64(time.Second))
	return Result{Allowed: false, Remaining: b.tokens, RetryAfter: wait}
}

// Sweep removes buckets idle for longer than TTL and returns how many were removed.
// A bucket idle that long has fully refilled, so dropping it loses no information.
func (l *Limiter) Sweep() int {
	if l.cfg.TTL <= 0 {
		return 0
	}
	cutoff := l.cfg.Now().Add(-l.cfg.TTL)
	removed := 0
	for i := range l.shards {
		s := &l.shards[i]
		s.mu.Lock()
		for k, b := range s.buckets {
			if b.last.Before(cutoff) {
				delete(s.buckets, k)
				removed++
			}
		}
		s.mu.Unlock()
	}
	return removed
}

// Len returns the number of tracked keys.
func (l *Limiter) Len() int {
	n := 0
	for i := range l.shards {
		s := &l.shards[i]
		s.mu.Lock()
		n += len(s.buckets)
		s.mu.Unlock()
	}
	return n
}
