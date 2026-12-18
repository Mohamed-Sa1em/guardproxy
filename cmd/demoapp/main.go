// Command demoapp is a tiny backend used to demo and benchmark guardproxy.
package main

import (
	"encoding/json"
	"flag"
	"log"
	"net/http"
	"time"
)

func main() {
	addr := flag.String("listen", ":9000", "listen address")
	flag.Parse()

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"message": "hello from the demo app",
			"path":    r.URL.Path,
		})
	})
	mux.HandleFunc("/admin", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("secret admin page\n"))
	})
	mux.HandleFunc("/search", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("results for: " + r.URL.Query().Get("q") + "\n"))
	})

	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	log.Printf("demoapp listening on %s", *addr)
	log.Fatal(srv.ListenAndServe())
}
