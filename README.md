# guardproxy

A small reverse proxy written in Go (standard library only) that sits in front of a web app and protects it with:

- **Per-client token-bucket rate limiting** (HTTP 429 + `Retry-After`)
- **Rule-based request filtering** (method allowlist, blocked paths, blocked user agents, regex patterns, body/header size caps)
- **Prometheus-format metrics** for allowed, rate-limited and blocked traffic, plus a latency histogram

It is a deliberately small version of what an edge network does for every request: identify the client, decide whether to let the request through, then forward it.

## Quick start

```bash
go build -o bin/ ./cmd/...

./bin/demoapp &                                    # demo backend on :9000
./bin/guardproxy -rate 10 -burst 20 \
                 -rules rules.example.json &       # proxy on :8080, admin on :9090

curl -i localhost:8080/                            # 200, proxied to the demo app
curl -i localhost:8080/admin                       # 403, blocked by rule "path"
curl -i -A sqlmap localhost:8080/                  # 403, blocked by rule "user_agent"
for i in $(seq 40); do curl -s -o /dev/null -w "%{http_code} " localhost:8080/; done  # 200s then 429s
curl localhost:9090/metrics                        # counters + latency histogram
```

With Docker: `docker compose up --build` (proxy on `:8080`, metrics on `:9090`).

### Flags

| Flag | Default | Meaning |
|---|---|---|
| `-listen` | `:8080` | Proxy address |
| `-admin` | `:9090` | Admin address (`/metrics`, `/healthz`) |
| `-upstream` | `http://127.0.0.1:9000` | Backend to protect |
| `-rate` | `10` | Tokens refilled per second, per client |
| `-burst` | `20` | Bucket capacity, per client |
| `-rules` | none | JSON rules file (see `rules.example.json`) |
| `-trust-xff` | `false` | Key clients by `X-Forwarded-For` (only behind a trusted load balancer) |

## How it works

```
client -> [identify client] -> [token bucket] -> [rule filter] -> httputil.ReverseProxy -> upstream
                                    |                 |
                                  429               403/405/413/431
```

- `internal/limiter`: sharded token buckets (64 shards, one mutex each, keyed by FNV hash of the client key). Buckets refill lazily on each request from elapsed time, so no background goroutine per client is needed. A periodic `Sweep` drops idle buckets so memory does not grow with the number of distinct clients.
- `internal/rules`: compiles the JSON config once (regexes included) into an immutable engine, safe for concurrent use.
- `internal/metrics`: atomic counters and a fixed-bucket latency histogram, rendered in Prometheus text format with no dependencies.
- `internal/proxy`: ties it together around `httputil.ReverseProxy` with a tuned connection pool.

## Design trade-offs

- **Token bucket over fixed window or sliding log.** A fixed window lets a client send 2x the limit across a window boundary. A sliding log is exact but stores a timestamp per request. A token bucket needs two numbers per client, allows controlled bursts, and gives an exact `Retry-After`.
- **Lazy refill.** Tokens are computed from elapsed time on each call instead of by a ticker. Cost is O(1) per request and zero background work per client.
- **Sharded locks.** One global mutex would serialise every request. Sharding by key hash means different clients almost never contend. Requests from the *same* client still serialise on one shard lock, which is what makes the limit exact.
- **Limiter runs before the rule engine.** The limiter is O(1) while regex rules are not, so a client flooding with requests that would be blocked anyway is throttled before it costs regex CPU. The downside is that blocked requests also spend tokens.
- **`X-Forwarded-For` is off by default.** If it were trusted automatically, any client could send a random header value per request and get a fresh bucket each time. It is only safe behind a load balancer you control. There is a test for this.
- **Per-process state.** Buckets live in memory, so limits are per proxy instance. Running N instances behind a load balancer allows up to N times the configured rate. A shared store (for example Redis) would fix that at the cost of a network hop per request; I chose not to add it here.
- **Clock handling.** The limiter takes an injectable clock for deterministic tests, and ignores a clock that jumps backwards instead of minting tokens.
- **Rules are static.** They load at startup. Hot reload is not implemented.

## Testing

```bash
make race     # go test -race -count=1 ./...
```

Tests cover limiter edge cases (burst, refill, refill cap after a long idle period, independent keys, `Retry-After` accuracy, backwards clock, invalid config, idle sweep), the rule boundaries (body size exactly at the limit, case-insensitive matching, invalid regex), and concurrency:

- 64 goroutines hammering one key with no refill allow **exactly** `burst` requests, never more.
- 500 real HTTP requests from 20 goroutines through the full proxy let exactly `burst` reach the upstream.

All tests pass with the race detector enabled.

## Load test results

Measured with the included generator (`cmd/loadtest`, closed loop, 64 concurrent connections, 10 s after a 2 s warmup, load spread over 1000 client IPs, example rules file active, limiter enabled but set high enough not to reject).

| Target | Throughput | p50 | p95 | p99 |
|---|---|---|---|---|
| Direct to demo app | 46,802 req/s | 1.17 ms | 3.18 ms | 5.71 ms |
| Through guardproxy | 12,527 req/s | 4.73 ms | 9.62 ms | 12.34 ms |

Every request returned 200 in both runs.

Limiter accuracy under load: one client sending at full speed (64 connections, 5 s) against `-rate 100 -burst 100` was allowed **599** requests out of 213,526. The expected count is 100 + 5 s x 100 = 600.

Limiter micro-benchmark (`make bench`): about 177 ns/op parallel on 2 vCPUs. This includes the cost of formatting the key string in the benchmark loop.

**Caveats.** These numbers come from a 2-vCPU sandbox where the load generator, the proxy and the backend all share the same two cores, so absolute throughput is far below what dedicated hardware would give. The direct run is the fair reference: the proxy adds an extra hop and per-request work (limiting, rule evaluation, a second connection to the upstream), and most of the drop from 46.8k to 12.5k req/s is the cost of proxying through shared CPUs. Treat the numbers as a relative comparison, not a capacity claim. Reproduce with:

```bash
./bin/demoapp &
./bin/guardproxy -rate 1000000 -burst 1000000 -rules rules.example.json -trust-xff &
./bin/loadtest -url http://127.0.0.1:8080/ -c 64 -d 10s -clients 1000
```

## Not done

- Distributed rate limiting across instances
- Hot reload of rules
- TLS termination
- Per-route limits
