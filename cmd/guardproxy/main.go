// Command guardproxy is a rate-limiting, rule-filtering reverse proxy.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Mohamed-Sa1em/guardproxy/internal/limiter"
	"github.com/Mohamed-Sa1em/guardproxy/internal/metrics"
	"github.com/Mohamed-Sa1em/guardproxy/internal/proxy"
	"github.com/Mohamed-Sa1em/guardproxy/internal/rules"
)

func main() {
	var (
		listen    = flag.String("listen", ":8080", "proxy listen address")
		admin     = flag.String("admin", ":9090", "admin listen address (/metrics, /healthz)")
		upstream  = flag.String("upstream", "http://127.0.0.1:9000", "upstream base URL")
		rate      = flag.Float64("rate", 10, "tokens refilled per second, per client")
		burst     = flag.Float64("burst", 20, "bucket capacity, per client")
		rulesPath = flag.String("rules", "", "path to JSON rules file (optional)")
		trustXFF  = flag.Bool("trust-xff", false, "trust X-Forwarded-For (only behind a trusted LB)")
	)
	flag.Parse()

	up, err := url.Parse(*upstream)
	if err != nil || up.Scheme == "" || up.Host == "" {
		log.Fatalf("invalid -upstream %q", *upstream)
	}

	var rc rules.Config
	if *rulesPath != "" {
		b, err := os.ReadFile(*rulesPath)
		if err != nil {
			log.Fatalf("read rules: %v", err)
		}
		if err := json.Unmarshal(b, &rc); err != nil {
			log.Fatalf("parse rules: %v", err)
		}
	}
	engine, err := rules.New(rc)
	if err != nil {
		log.Fatalf("compile rules: %v", err)
	}

	lim := limiter.New(limiter.Config{Rate: *rate, Burst: *burst, TTL: 10 * time.Minute})
	reg := metrics.New()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Periodically drop idle buckets so memory does not grow with unique clients.
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				lim.Sweep()
			}
		}
	}()

	handler := proxy.New(proxy.Options{
		Upstream: up, Limiter: lim, Rules: engine, Metrics: reg, TrustForwardedFor: *trustXFF,
	})
	srv := &http.Server{
		Addr:              *listen,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       90 * time.Second,
	}

	adminMux := http.NewServeMux()
	adminMux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		reg.Render(w)
	})
	adminMux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	adminSrv := &http.Server{Addr: *admin, Handler: adminMux, ReadHeaderTimeout: 5 * time.Second}

	go func() {
		log.Printf("admin listening on %s", *admin)
		if err := adminSrv.ListenAndServe(); err != http.ErrServerClosed {
			log.Fatalf("admin: %v", err)
		}
	}()
	go func() {
		log.Printf("proxy listening on %s -> %s (rate=%g/s burst=%g)", *listen, *upstream, *rate, *burst)
		if err := srv.ListenAndServe(); err != http.ErrServerClosed {
			log.Fatalf("proxy: %v", err)
		}
	}()

	<-ctx.Done()
	log.Println("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	_ = adminSrv.Shutdown(shutdownCtx)
}
