package limiter

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeClock is a manually advanced clock.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{t: time.Unix(1_700_000_000, 0)} }
func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func TestBurstThenReject(t *testing.T) {
	clk := newFakeClock()
	l := New(Config{Rate: 1, Burst: 3, Now: clk.Now})
	for i := 0; i < 3; i++ {
		if !l.Allow("a").Allowed {
			t.Fatalf("request %d should be allowed within burst", i)
		}
	}
	if l.Allow("a").Allowed {
		t.Fatal("request beyond burst should be rejected")
	}
}

func TestRefillOverTime(t *testing.T) {
	clk := newFakeClock()
	l := New(Config{Rate: 2, Burst: 2, Now: clk.Now}) // 2 tokens/sec
	l.Allow("a")
	l.Allow("a")
	if l.Allow("a").Allowed {
		t.Fatal("bucket should be empty")
	}
	clk.Advance(500 * time.Millisecond) // +1 token
	if !l.Allow("a").Allowed {
		t.Fatal("one token should have refilled after 500ms")
	}
	if l.Allow("a").Allowed {
		t.Fatal("only one token should have refilled")
	}
}

func TestRefillCappedAtBurst(t *testing.T) {
	clk := newFakeClock()
	l := New(Config{Rate: 100, Burst: 5, Now: clk.Now})
	l.Allow("a")
	clk.Advance(time.Hour) // would be 360000 tokens uncapped
	allowed := 0
	for i := 0; i < 20; i++ {
		if l.Allow("a").Allowed {
			allowed++
		}
	}
	if allowed != 5 {
		t.Fatalf("expected exactly burst (5) allowed after long idle, got %d", allowed)
	}
}

func TestKeysAreIndependent(t *testing.T) {
	clk := newFakeClock()
	l := New(Config{Rate: 1, Burst: 1, Now: clk.Now})
	if !l.Allow("a").Allowed || l.Allow("a").Allowed {
		t.Fatal("key a should allow once then reject")
	}
	if !l.Allow("b").Allowed {
		t.Fatal("key b must not be affected by key a")
	}
}

func TestRetryAfter(t *testing.T) {
	clk := newFakeClock()
	l := New(Config{Rate: 2, Burst: 1, Now: clk.Now})
	l.Allow("a")
	r := l.Allow("a")
	if r.Allowed {
		t.Fatal("should be rejected")
	}
	if r.RetryAfter != 500*time.Millisecond {
		t.Fatalf("RetryAfter = %v, want 500ms", r.RetryAfter)
	}
	clk.Advance(r.RetryAfter)
	if !l.Allow("a").Allowed {
		t.Fatal("should be allowed after waiting RetryAfter")
	}
}

func TestClockGoingBackwardsDoesNotMintTokens(t *testing.T) {
	clk := newFakeClock()
	l := New(Config{Rate: 1, Burst: 1, Now: clk.Now})
	l.Allow("a")
	clk.Advance(-time.Hour)
	if l.Allow("a").Allowed {
		t.Fatal("a backwards clock must not grant tokens")
	}
}

func TestInvalidConfigGetsSafeDefaults(t *testing.T) {
	l := New(Config{Rate: -5, Burst: 0})
	if !l.Allow("a").Allowed {
		t.Fatal("defaults should allow the first request")
	}
	if l.Allow("a").Allowed {
		t.Fatal("default burst is 1, second immediate request must be rejected")
	}
}

func TestSweepRemovesOnlyIdleBuckets(t *testing.T) {
	clk := newFakeClock()
	l := New(Config{Rate: 1, Burst: 1, TTL: time.Minute, Now: clk.Now})
	l.Allow("old")
	clk.Advance(2 * time.Minute)
	l.Allow("fresh")
	if got := l.Sweep(); got != 1 {
		t.Fatalf("Sweep removed %d, want 1", got)
	}
	if l.Len() != 1 {
		t.Fatalf("Len = %d, want 1", l.Len())
	}
	// A swept key starts with a full bucket again.
	if !l.Allow("old").Allowed {
		t.Fatal("swept key should get a fresh bucket")
	}
}

// Under heavy concurrency on a single key with no refill, exactly Burst
// requests may succeed. Any more would be a race or a double-spend.
func TestConcurrentSingleKeyNeverExceedsBurst(t *testing.T) {
	clk := newFakeClock() // frozen: no refill
	const burst = 100
	l := New(Config{Rate: 1, Burst: burst, Now: clk.Now})

	var allowed atomic.Int64
	var wg sync.WaitGroup
	for g := 0; g < 64; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				if l.Allow("shared").Allowed {
					allowed.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	if got := allowed.Load(); got != burst {
		t.Fatalf("allowed %d requests, want exactly %d", got, burst)
	}
}

// Many keys in parallel: each key gets its own full burst independently.
func TestConcurrentManyKeys(t *testing.T) {
	clk := newFakeClock()
	const keys, burst = 200, 5
	l := New(Config{Rate: 1, Burst: burst, Now: clk.Now})

	var allowed atomic.Int64
	var wg sync.WaitGroup
	for k := 0; k < keys; k++ {
		for g := 0; g < 4; g++ {
			wg.Add(1)
			go func(key string) {
				defer wg.Done()
				for i := 0; i < 10; i++ {
					if l.Allow(key).Allowed {
						allowed.Add(1)
					}
				}
			}(fmt.Sprintf("10.0.0.%d", k))
		}
	}
	wg.Wait()
	if got, want := allowed.Load(), int64(keys*burst); got != want {
		t.Fatalf("allowed %d, want %d", got, want)
	}
	if l.Len() != keys {
		t.Fatalf("Len = %d, want %d", l.Len(), keys)
	}
}

func BenchmarkAllowParallel(b *testing.B) {
	l := New(Config{Rate: 1e9, Burst: 1e9})
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			l.Allow(fmt.Sprintf("10.0.%d.%d", (i>>8)&0xff, i&0xff))
			i++
		}
	})
}
