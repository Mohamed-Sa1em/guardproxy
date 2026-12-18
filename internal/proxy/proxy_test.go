package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mohamed-Sa1em/guardproxy/internal/limiter"
	"github.com/Mohamed-Sa1em/guardproxy/internal/metrics"
	"github.com/Mohamed-Sa1em/guardproxy/internal/rules"
)

type harness struct {
	proxy    *httptest.Server
	upstream *httptest.Server
	hits     *atomic.Int64
	reg      *metrics.Registry
}

func newHarness(t *testing.T, lim limiter.Config, rc rules.Config, trustXFF bool) *harness {
	t.Helper()
	var hits atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("upstream ok"))
	}))
	u, _ := url.Parse(up.URL)
	eng, err := rules.New(rc)
	if err != nil {
		t.Fatal(err)
	}
	reg := metrics.New()
	p := httptest.NewServer(New(Options{
		Upstream: u, Limiter: limiter.New(lim), Rules: eng, Metrics: reg, TrustForwardedFor: trustXFF,
	}))
	t.Cleanup(func() { p.Close(); up.Close() })
	return &harness{proxy: p, upstream: up, hits: &hits, reg: reg}
}

func get(t *testing.T, url string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestForwardsAllowedRequests(t *testing.T) {
	h := newHarness(t, limiter.Config{Rate: 100, Burst: 100}, rules.Config{}, false)
	resp, body := get(t, h.proxy.URL+"/hello", nil)
	if resp.StatusCode != 200 || body != "upstream ok" {
		t.Fatalf("got %d %q", resp.StatusCode, body)
	}
	if h.reg.Allowed() != 1 {
		t.Fatalf("allowed metric = %d, want 1", h.reg.Allowed())
	}
}

func TestRateLimitReturns429WithRetryAfter(t *testing.T) {
	// Rate is tiny so no refill happens during the test.
	h := newHarness(t, limiter.Config{Rate: 0.001, Burst: 2}, rules.Config{}, false)
	for i := 0; i < 2; i++ {
		if resp, _ := get(t, h.proxy.URL, nil); resp.StatusCode != 200 {
			t.Fatalf("request %d: status %d", i, resp.StatusCode)
		}
	}
	resp, _ := get(t, h.proxy.URL, nil)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", resp.StatusCode)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Fatal("missing Retry-After header")
	}
	if h.hits.Load() != 2 {
		t.Fatalf("upstream saw %d requests, want 2 (limited request must not reach it)", h.hits.Load())
	}
	if h.reg.RateLimited() != 1 {
		t.Fatalf("rate_limited metric = %d, want 1", h.reg.RateLimited())
	}
}

func TestRuleBlockDoesNotReachUpstream(t *testing.T) {
	h := newHarness(t, limiter.Config{Rate: 100, Burst: 100}, rules.Config{BlockedPaths: []string{"/admin"}}, false)
	resp, body := get(t, h.proxy.URL+"/admin/panel", nil)
	if resp.StatusCode != 403 || !strings.Contains(body, "path") {
		t.Fatalf("got %d %q", resp.StatusCode, body)
	}
	if h.hits.Load() != 0 {
		t.Fatal("blocked request reached upstream")
	}
	if h.reg.BlockedTotal() != 1 {
		t.Fatalf("blocked metric = %d, want 1", h.reg.BlockedTotal())
	}
}

func TestXForwardedForIgnoredUnlessTrusted(t *testing.T) {
	// Not trusted: spoofed XFF must NOT give a client a fresh bucket.
	h := newHarness(t, limiter.Config{Rate: 0.001, Burst: 1}, rules.Config{}, false)
	get(t, h.proxy.URL, map[string]string{"X-Forwarded-For": "1.1.1.1"})
	resp, _ := get(t, h.proxy.URL, map[string]string{"X-Forwarded-For": "2.2.2.2"})
	if resp.StatusCode != 429 {
		t.Fatalf("spoofed XFF bypassed the limit: status %d", resp.StatusCode)
	}

	// Trusted: distinct XFF values are distinct clients.
	h2 := newHarness(t, limiter.Config{Rate: 0.001, Burst: 1}, rules.Config{}, true)
	get(t, h2.proxy.URL, map[string]string{"X-Forwarded-For": "1.1.1.1"})
	resp, _ = get(t, h2.proxy.URL, map[string]string{"X-Forwarded-For": "2.2.2.2"})
	if resp.StatusCode != 200 {
		t.Fatalf("trusted XFF should separate clients, got %d", resp.StatusCode)
	}
}

func TestUpstreamDownReturns502(t *testing.T) {
	h := newHarness(t, limiter.Config{Rate: 100, Burst: 100}, rules.Config{}, false)
	h.upstream.Close()
	resp, _ := get(t, h.proxy.URL, nil)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", resp.StatusCode)
	}
}

func TestClientKey(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "203.0.113.9:5555"
	if got := ClientKey(r, false); got != "203.0.113.9" {
		t.Fatalf("got %q", got)
	}
	r.Header.Set("X-Forwarded-For", "198.51.100.7, 10.0.0.1")
	if got := ClientKey(r, true); got != "198.51.100.7" {
		t.Fatalf("got %q", got)
	}
	r.Header.Set("X-Forwarded-For", "not-an-ip")
	if got := ClientKey(r, true); got != "203.0.113.9" {
		t.Fatalf("garbage XFF should fall back to RemoteAddr, got %q", got)
	}
}

// End to end under concurrency: with a frozen-rate bucket, exactly Burst
// requests from one client reach the upstream no matter how many are sent.
func TestConcurrentRequestsNeverExceedBurst(t *testing.T) {
	const burst = 50
	h := newHarness(t, limiter.Config{Rate: 0.0001, Burst: burst}, rules.Config{}, false)

	var ok, limited atomic.Int64
	var wg sync.WaitGroup
	client := &http.Client{Timeout: 5 * time.Second}
	for g := 0; g < 20; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				resp, err := client.Get(h.proxy.URL)
				if err != nil {
					t.Error(err)
					return
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				switch resp.StatusCode {
				case 200:
					ok.Add(1)
				case 429:
					limited.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	if ok.Load() != burst {
		t.Fatalf("%d requests succeeded, want exactly %d", ok.Load(), burst)
	}
	if ok.Load()+limited.Load() != 500 {
		t.Fatalf("lost requests: ok=%d limited=%d", ok.Load(), limited.Load())
	}
	if h.hits.Load() != burst {
		t.Fatalf("upstream hits = %d, want %d", h.hits.Load(), burst)
	}
}
