// Package rules implements simple rule-based request filtering.
package rules

import (
	"net/http"
	"regexp"
	"strings"
)

// Config is the declarative rule set (loaded from JSON).
type Config struct {
	AllowedMethods  []string `json:"allowed_methods"`     // empty = allow all
	BlockedPaths    []string `json:"blocked_paths"`       // path prefixes
	BlockedUAs      []string `json:"blocked_user_agents"` // case-insensitive substrings
	BlockedPatterns []string `json:"blocked_patterns"`    // regexes matched against path+query
	MaxBodyBytes    int64    `json:"max_body_bytes"`      // 0 = unlimited
	MaxHeaderBytes  int      `json:"max_header_bytes"`    // 0 = unlimited (total of names+values)
}

// Decision is the result of evaluating a request.
type Decision struct {
	Block  bool
	Status int
	Rule   string // short rule name, used as a metrics label
}

// Engine evaluates compiled rules. It is immutable and safe for concurrent use.
type Engine struct {
	methods  map[string]struct{}
	paths    []string
	uas      []string
	patterns []*regexp.Regexp
	maxBody  int64
	maxHdr   int
}

// New compiles a Config. It returns an error for invalid regexes.
func New(c Config) (*Engine, error) {
	e := &Engine{maxBody: c.MaxBodyBytes, maxHdr: c.MaxHeaderBytes}
	if len(c.AllowedMethods) > 0 {
		e.methods = make(map[string]struct{}, len(c.AllowedMethods))
		for _, m := range c.AllowedMethods {
			e.methods[strings.ToUpper(m)] = struct{}{}
		}
	}
	e.paths = append(e.paths, c.BlockedPaths...)
	for _, ua := range c.BlockedUAs {
		e.uas = append(e.uas, strings.ToLower(ua))
	}
	for _, p := range c.BlockedPatterns {
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, err
		}
		e.patterns = append(e.patterns, re)
	}
	return e, nil
}

// Evaluate returns the first matching block decision, or Block=false.
func (e *Engine) Evaluate(r *http.Request) Decision {
	if e.methods != nil {
		if _, ok := e.methods[r.Method]; !ok {
			return Decision{true, http.StatusMethodNotAllowed, "method"}
		}
	}
	for _, p := range e.paths {
		if strings.HasPrefix(r.URL.Path, p) {
			return Decision{true, http.StatusForbidden, "path"}
		}
	}
	if len(e.uas) > 0 {
		ua := strings.ToLower(r.UserAgent())
		for _, b := range e.uas {
			if strings.Contains(ua, b) {
				return Decision{true, http.StatusForbidden, "user_agent"}
			}
		}
	}
	if len(e.patterns) > 0 {
		target := r.URL.Path
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		for _, re := range e.patterns {
			if re.MatchString(target) {
				return Decision{true, http.StatusForbidden, "pattern"}
			}
		}
	}
	if e.maxBody > 0 && r.ContentLength > e.maxBody {
		return Decision{true, http.StatusRequestEntityTooLarge, "body_size"}
	}
	if e.maxHdr > 0 {
		total := 0
		for k, vs := range r.Header {
			total += len(k)
			for _, v := range vs {
				total += len(v)
			}
		}
		if total > e.maxHdr {
			return Decision{true, http.StatusRequestHeaderFieldsTooLarge, "header_size"}
		}
	}
	return Decision{}
}
