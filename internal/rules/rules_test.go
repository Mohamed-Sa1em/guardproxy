package rules

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func req(method, target string, hdr map[string]string, body string) *http.Request {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	return r
}

func mustEngine(t *testing.T, c Config) *Engine {
	t.Helper()
	e, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestEmptyConfigAllowsEverything(t *testing.T) {
	e := mustEngine(t, Config{})
	if e.Evaluate(req("DELETE", "/anything?x=1", nil, "")).Block {
		t.Fatal("empty config must not block")
	}
}

func TestMethodAllowlist(t *testing.T) {
	e := mustEngine(t, Config{AllowedMethods: []string{"get", "POST"}})
	if e.Evaluate(req("GET", "/", nil, "")).Block {
		t.Fatal("GET should be allowed (case-insensitive config)")
	}
	d := e.Evaluate(req("DELETE", "/", nil, ""))
	if !d.Block || d.Status != 405 || d.Rule != "method" {
		t.Fatalf("unexpected decision %+v", d)
	}
}

func TestBlockedPathPrefix(t *testing.T) {
	e := mustEngine(t, Config{BlockedPaths: []string{"/admin"}})
	for _, p := range []string{"/admin", "/admin/users"} {
		if d := e.Evaluate(req("GET", p, nil, "")); !d.Block || d.Rule != "path" || d.Status != 403 {
			t.Fatalf("%s: unexpected decision %+v", p, d)
		}
	}
	if e.Evaluate(req("GET", "/public", nil, "")).Block {
		t.Fatal("/public should be allowed")
	}
}

func TestBlockedUserAgentCaseInsensitive(t *testing.T) {
	e := mustEngine(t, Config{BlockedUAs: []string{"sqlmap"}})
	d := e.Evaluate(req("GET", "/", map[string]string{"User-Agent": "SQLMap/1.7"}, ""))
	if !d.Block || d.Rule != "user_agent" {
		t.Fatalf("unexpected decision %+v", d)
	}
	if e.Evaluate(req("GET", "/", map[string]string{"User-Agent": "curl/8"}, "")).Block {
		t.Fatal("curl should be allowed")
	}
}

func TestBlockedPatternMatchesPathAndQuery(t *testing.T) {
	e := mustEngine(t, Config{BlockedPatterns: []string{`(?i)union\s+select`, `\.\./`}})
	if d := e.Evaluate(req("GET", "/files/../etc/passwd", nil, "")); !d.Block || d.Rule != "pattern" {
		t.Fatalf("path traversal should be blocked, got %+v", d)
	}
	if e.Evaluate(req("GET", "/search?q=hello", nil, "")).Block {
		t.Fatal("benign query should pass")
	}
}

func TestInvalidRegexReturnsError(t *testing.T) {
	if _, err := New(Config{BlockedPatterns: []string{"("}}); err == nil {
		t.Fatal("expected error for invalid regex")
	}
}

func TestBodySizeLimit(t *testing.T) {
	e := mustEngine(t, Config{MaxBodyBytes: 10})
	if e.Evaluate(req("POST", "/", nil, "0123456789")).Block {
		t.Fatal("body exactly at the limit should pass (boundary)")
	}
	d := e.Evaluate(req("POST", "/", nil, "0123456789X"))
	if !d.Block || d.Status != 413 || d.Rule != "body_size" {
		t.Fatalf("unexpected decision %+v", d)
	}
}

func TestHeaderSizeLimit(t *testing.T) {
	e := mustEngine(t, Config{MaxHeaderBytes: 50})
	big := map[string]string{"X-Big": strings.Repeat("a", 100)}
	d := e.Evaluate(req("GET", "/", big, ""))
	if !d.Block || d.Status != 431 || d.Rule != "header_size" {
		t.Fatalf("unexpected decision %+v", d)
	}
}
