// Command loadtest is a small closed-loop HTTP load generator that reports
// throughput and latency percentiles, split by HTTP status class.
package main

import (
	"flag"
	"fmt"
	"io"
	"net/http"
	"sort"
	"sync"
	"time"
)

type sample struct {
	d      time.Duration
	status int
}

func pct(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	i := int(float64(len(sorted))*p+0.5) - 1
	if i < 0 {
		i = 0
	}
	if i >= len(sorted) {
		i = len(sorted) - 1
	}
	return sorted[i]
}

func main() {
	var (
		url      = flag.String("url", "http://127.0.0.1:8080/", "target URL")
		conc     = flag.Int("c", 64, "concurrent workers")
		dur      = flag.Duration("d", 10*time.Second, "test duration")
		warmup   = flag.Duration("warmup", 2*time.Second, "warmup duration (not measured)")
		xffCount = flag.Int("clients", 0, "if >0, spread load over N fake client IPs via X-Forwarded-For (needs -trust-xff on the proxy)")
	)
	flag.Parse()

	tr := &http.Transport{MaxIdleConns: *conc * 2, MaxIdleConnsPerHost: *conc * 2, MaxConnsPerHost: *conc * 2}
	client := &http.Client{Transport: tr, Timeout: 10 * time.Second}

	run := func(d time.Duration) []sample {
		var mu sync.Mutex
		var all []sample
		deadline := time.Now().Add(d)
		var wg sync.WaitGroup
		for w := 0; w < *conc; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				local := make([]sample, 0, 1<<14)
				i := 0
				for time.Now().Before(deadline) {
					req, _ := http.NewRequest("GET", *url, nil)
					if *xffCount > 0 {
						n := (w*7919 + i) % *xffCount
						req.Header.Set("X-Forwarded-For", fmt.Sprintf("10.%d.%d.%d", (n>>16)&0xff, (n>>8)&0xff, n&0xff))
					}
					i++
					t0 := time.Now()
					resp, err := client.Do(req)
					el := time.Since(t0)
					if err != nil {
						local = append(local, sample{el, 0})
						continue
					}
					_, _ = io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
					local = append(local, sample{el, resp.StatusCode})
				}
				mu.Lock()
				all = append(all, local...)
				mu.Unlock()
			}(w)
		}
		wg.Wait()
		return all
	}

	if *warmup > 0 {
		run(*warmup)
	}
	start := time.Now()
	samples := run(*dur)
	elapsed := time.Since(start)

	byStatus := map[int]int{}
	var lat []time.Duration
	for _, s := range samples {
		byStatus[s.status]++
		lat = append(lat, s.d)
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })

	fmt.Printf("url:         %s\n", *url)
	fmt.Printf("concurrency: %d\n", *conc)
	fmt.Printf("duration:    %s\n", elapsed.Round(time.Millisecond))
	fmt.Printf("requests:    %d\n", len(samples))
	fmt.Printf("throughput:  %.0f req/s\n", float64(len(samples))/elapsed.Seconds())
	fmt.Printf("latency p50: %s\n", pct(lat, 0.50))
	fmt.Printf("latency p95: %s\n", pct(lat, 0.95))
	fmt.Printf("latency p99: %s\n", pct(lat, 0.99))
	fmt.Printf("latency max: %s\n", lat[len(lat)-1])
	codes := make([]int, 0, len(byStatus))
	for c := range byStatus {
		codes = append(codes, c)
	}
	sort.Ints(codes)
	for _, c := range codes {
		fmt.Printf("status %3d:  %d\n", c, byStatus[c])
	}
}
