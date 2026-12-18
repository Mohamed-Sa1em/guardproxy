package metrics

import (
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCountersAndRender(t *testing.T) {
	r := New()
	r.IncAllowed()
	r.IncAllowed()
	r.IncRateLimited()
	r.IncBlocked("path")
	r.IncBlocked("path")
	r.IncBlocked("user_agent")

	var sb strings.Builder
	r.Render(&sb)
	out := sb.String()
	for _, want := range []string{
		`guardproxy_requests_total{outcome="allowed"} 2`,
		`guardproxy_requests_total{outcome="rate_limited"} 1`,
		`guardproxy_blocked_total{rule="path"} 2`,
		`guardproxy_blocked_total{rule="user_agent"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q\n%s", want, out)
		}
	}
}

func TestHistogramIsCumulative(t *testing.T) {
	r := New()
	r.ObserveLatency(200 * time.Microsecond) // <= 0.0005
	r.ObserveLatency(3 * time.Millisecond)   // <= 0.005
	r.ObserveLatency(5 * time.Second)        // +Inf only

	var sb strings.Builder
	r.Render(&sb)
	out := sb.String()
	for _, want := range []string{
		`le="0.0005"} 1`,
		`le="0.005"} 2`,
		`le="1"} 2`,
		`le="+Inf"} 3`,
		`_count 3`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q\n%s", want, out)
		}
	}
}

func TestConcurrentUpdates(t *testing.T) {
	r := New()
	var wg sync.WaitGroup
	for g := 0; g < 50; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 1000; i++ {
				r.IncAllowed()
				r.IncBlocked("x")
				r.ObserveLatency(time.Millisecond)
			}
		}()
	}
	wg.Wait()
	if r.Allowed() != 50000 || r.BlockedTotal() != 50000 {
		t.Fatalf("allowed=%d blocked=%d, want 50000 each", r.Allowed(), r.BlockedTotal())
	}
}
