// Package proxy wires the rate limiter and rule engine in front of a reverse proxy.
package proxy

import (
	"math"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Mohamed-Sa1em/guardproxy/internal/limiter"
	"github.com/Mohamed-Sa1em/guardproxy/internal/metrics"
	"github.com/Mohamed-Sa1em/guardproxy/internal/rules"
)

// Options configures the Handler.
type Options struct {
	Upstream *url.URL
	Limiter  *limiter.Limiter
	Rules    *rules.Engine
	Metrics  *metrics.Registry

	// TrustForwardedFor makes the client key the left-most X-Forwarded-For
	// entry. Only enable it when the proxy sits behind a trusted load balancer;
	// otherwise clients can spoof it to dodge rate limits.
	TrustForwardedFor bool
}

// New returns the protected reverse-proxy handler.
//
// Request pipeline: identify client -> rate limit -> rule filter -> proxy.
// The limiter runs first because it is O(1); that way a client flooding us with
// requests that would be blocked anyway is throttled before we spend CPU on
// regex rules.
func New(o Options) http.Handler {
	rp := httputil.NewSingleHostReverseProxy(o.Upstream)
	rp.Transport = &http.Transport{
		MaxIdleConns:        1024,
		MaxIdleConnsPerHost: 1024,
		IdleConnTimeout:     90 * time.Second,
		DialContext:         (&net.Dialer{Timeout: 3 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	}
	rp.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, _ error) {
		o.Metrics.IncUpstreamErr()
		http.Error(w, "bad gateway", http.StatusBadGateway)
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		defer func() { o.Metrics.ObserveLatency(time.Since(start)) }()

		key := ClientKey(r, o.TrustForwardedFor)

		res := o.Limiter.Allow(key)
		w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(int(math.Floor(res.Remaining))))
		if !res.Allowed {
			o.Metrics.IncRateLimited()
			secs := int(math.Ceil(res.RetryAfter.Seconds()))
			if secs < 1 {
				secs = 1
			}
			w.Header().Set("Retry-After", strconv.Itoa(secs))
			http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
			return
		}

		if d := o.Rules.Evaluate(r); d.Block {
			o.Metrics.IncBlocked(d.Rule)
			http.Error(w, "blocked by rule: "+d.Rule, d.Status)
			return
		}

		o.Metrics.IncAllowed()
		rp.ServeHTTP(w, r)
	})
}

// ClientKey returns the identifier used for rate limiting.
func ClientKey(r *http.Request, trustXFF bool) string {
	if trustXFF {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			first := strings.TrimSpace(strings.Split(xff, ",")[0])
			if ip := net.ParseIP(first); ip != nil {
				return ip.String()
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
