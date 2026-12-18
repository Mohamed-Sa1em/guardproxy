// Package metrics keeps lock-light counters and a latency histogram and renders
// them in the Prometheus text exposition format, with no external dependencies.
package metrics

import (
	"fmt"
	"io"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// Upper bounds (seconds) of the latency histogram buckets.
var latencyBuckets = []float64{0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1}

// Registry holds all proxy metrics.
type Registry struct {
	allowed     atomic.Uint64
	rateLimited atomic.Uint64
	upstreamErr atomic.Uint64

	mu      sync.Mutex
	blocked map[string]uint64 // by rule name

	histCounts [12]atomic.Uint64 // len(latencyBuckets)+1 (+Inf)
	histSum    atomic.Uint64     // nanoseconds
	histTotal  atomic.Uint64
}

// New returns an empty Registry.
func New() *Registry { return &Registry{blocked: make(map[string]uint64)} }

func (r *Registry) IncAllowed()     { r.allowed.Add(1) }
func (r *Registry) IncRateLimited() { r.rateLimited.Add(1) }
func (r *Registry) IncUpstreamErr() { r.upstreamErr.Add(1) }

// IncBlocked counts a request rejected by the named filter rule.
func (r *Registry) IncBlocked(rule string) {
	r.mu.Lock()
	r.blocked[rule]++
	r.mu.Unlock()
}

// Allowed, RateLimited and BlockedTotal expose counts for tests.
func (r *Registry) Allowed() uint64     { return r.allowed.Load() }
func (r *Registry) RateLimited() uint64 { return r.rateLimited.Load() }
func (r *Registry) BlockedTotal() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	var n uint64
	for _, v := range r.blocked {
		n += v
	}
	return n
}

// ObserveLatency records the time the proxy spent handling one request.
func (r *Registry) ObserveLatency(d time.Duration) {
	s := d.Seconds()
	i := len(latencyBuckets)
	for j, ub := range latencyBuckets {
		if s <= ub {
			i = j
			break
		}
	}
	r.histCounts[i].Add(1)
	r.histSum.Add(uint64(d.Nanoseconds()))
	r.histTotal.Add(1)
}

// Render writes metrics in Prometheus text format.
func (r *Registry) Render(w io.Writer) {
	fmt.Fprintln(w, "# HELP guardproxy_requests_total Requests handled, by outcome.")
	fmt.Fprintln(w, "# TYPE guardproxy_requests_total counter")
	fmt.Fprintf(w, "guardproxy_requests_total{outcome=\"allowed\"} %d\n", r.allowed.Load())
	fmt.Fprintf(w, "guardproxy_requests_total{outcome=\"rate_limited\"} %d\n", r.rateLimited.Load())
	fmt.Fprintf(w, "guardproxy_requests_total{outcome=\"upstream_error\"} %d\n", r.upstreamErr.Load())

	r.mu.Lock()
	rules := make([]string, 0, len(r.blocked))
	for k := range r.blocked {
		rules = append(rules, k)
	}
	sort.Strings(rules)
	fmt.Fprintln(w, "# HELP guardproxy_blocked_total Requests blocked by a filter rule.")
	fmt.Fprintln(w, "# TYPE guardproxy_blocked_total counter")
	for _, k := range rules {
		fmt.Fprintf(w, "guardproxy_blocked_total{rule=%q} %d\n", k, r.blocked[k])
	}
	r.mu.Unlock()

	fmt.Fprintln(w, "# HELP guardproxy_request_duration_seconds Time spent handling a request.")
	fmt.Fprintln(w, "# TYPE guardproxy_request_duration_seconds histogram")
	var cum uint64
	for i, ub := range latencyBuckets {
		cum += r.histCounts[i].Load()
		fmt.Fprintf(w, "guardproxy_request_duration_seconds_bucket{le=\"%g\"} %d\n", ub, cum)
	}
	cum += r.histCounts[len(latencyBuckets)].Load()
	fmt.Fprintf(w, "guardproxy_request_duration_seconds_bucket{le=\"+Inf\"} %d\n", cum)
	fmt.Fprintf(w, "guardproxy_request_duration_seconds_sum %g\n", float64(r.histSum.Load())/1e9)
	fmt.Fprintf(w, "guardproxy_request_duration_seconds_count %d\n", r.histTotal.Load())
}
