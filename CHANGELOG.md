# Changelog

All notable changes to this project are documented here.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.4.5] - 2026-12-31

### Added
- Optional `proxy.request_timeout_budget`: single deadline covering all upstream attempts and retry backoff for one request. Absent or `0` leaves existing timeout behavior unchanged.
- Bounded HTTP status-class request counters, in-flight request gauge, retry-attempts counter, passive ejection + half-open counters, and passive ejection gauge.
- `/status` endpoint additions: uptime, config identifier (hash of normalized config). All existing JSON fields preserved.
- `FuzzConfigParse` with CI-friendly 5-second seed run in `internal/config`.
- Focused tests raising `cmd/loadbear` coverage to 70%+, `internal/backend` to 90%+, `internal/health` to 89%+.
- Reload-file, signal-drain, shutdown, admin, banner, and version startup tests in `cmd/loadbear`.

### Changed
- **Breaking change for dashboards**: backend metric labels are now deterministic URL-derived slugs instead of positional `backend-N` identifiers. Labels remain stable across reloads and when backends are added/removed/ reordered.
- Retry semantics documented: `proxy.retry_max_attempts` counts total attempts including the initial one (`2` = one retry, `1` = retries explicitly disabled).
- Startup-only config fields kept immutable across reloads; only P2/P3/P4 reloadable fields are swapped.
- All remaining test `time.Sleep` synchronization replaced with deadline polling, channels, and timers.
- P4 label scheme updated to eliminate raw-URL label cardinality risk.

### Fixed
- Race condition discovered during P4 validation: reload config pointer swap made handler state unsafe under concurrent reloads; corrected by keeping startup-only config immutable and synchronizing only reloadable fields.
- `nil`-backend edge case in bounded label assignment (counting now considers only configured backends).
- Startup-only reload behavior invariant: added backends inherit startup circuit/passive settings, not later startup-only config changes.

## [0.4.4] - 2026-12-31

### Added
- Opt-in passive health ejection via the new `passive_health` config block: per-backend consecutive dial/timeout/5xx failure tracking, configurable failure threshold (default 5) and ejection cooldown (default 30s), half-open re-admission reusing existing circuit-breaker primitives. Disabled by default — existing configs behave exactly as before
- `weighted_round_robin` strategy alias for `smooth_weighted_round_robin`
- Per-strategy balancer benchmarks, wired into bench scripts
- `examples/config.weighted.yaml` weighted configuration example
- Trusted-source `X-Forwarded-For` test coverage for `ip_hash`

### Changed
- Passive health settings applied consistently at startup and on reload (centralized in `NewHandler`)
- Centralized balancing strategy validation with actionable unknown-strategy errors
- README and example configs updated for passive health and strategy options

### Fixed
- Stabilized health-reload cancellation test with deadline polling (replaces bare sleep)
- Corrected per-strategy distribution test assumptions (`least_connections`, `ip_hash`)
- Removed atomic value copy flagged by `go vet`

## [0.4.3] - 2026-12-30

### Fixed
- Fixed flaky `TestHealthReloadCancelsInflightCheckWithoutChangingBackendHealth` test by adding retry loop for health check cancellation
- Fixed `golangci-lint` CI failure by adding `setup-go` step to lint job
- Reverted `.golangci.yml` to v1 schema for compatibility with golangci-lint v1.64.8
- Fixed release build failure on all 6 platform jobs: `-trimpath` was incorrectly passed inside `-ldflags` (it is a `go build` flag, not a linker flag), causing the Go linker to dump usage and exit 1
- Added `-buildvcs=false` to release builds for reliable CI builds without VCS metadata

### CI/CD
- Pinned Go version to `1.24` in test and lint jobs
- Pinned `golangci-lint` version to `v1.64.8` in CI workflow
- Added `setup-go@v5` with Go 1.24 to lint job to prevent typecheck errors with newer Go versions


## [0.4.2] - 2026-12-30

### Fixed
- Updated `golangci-lint-action` to `v6` with `version: latest` in CI workflow
- Migrated `.golangci.yml` configuration to v2 schema for Go 1.22 compatibility
- Fixed `YAMLDuration` type conversion errors in `internal/config/config_test.go`
- Fixed missing type declarations in composite literals in `internal/proxy/proxy_test.go`
- Added missing `yaml` package import in `internal/config/config.go` and `internal/config/config_test.go`
- Fixed unchecked error returns from `Close()`, `Write()`, and channel receive operations across test files
- Resolved all `golangci-lint` issues (0 issues remaining)

### Changed
- Upgraded local `golangci-lint` binary to v2 for Go 1.22 support
- Improved test assertions for cancellation and timeout scenarios in `internal/proxy/proxy_test.go`

### CI/CD
- All build jobs (darwin/linux/windows × amd64/arm64) now pass successfully
- Lint job passes with zero errors and warnings


## [0.4.1] - 2026-12-30

### Added

- Tunnel active gauges, duration histogram, and per-backend close-reason counters; ambiguous close causes are reported as `unknown`.
- Opt-in `proxy.circuit_count_tunnel_errors` breaker accounting for upstream tunnel I/O errors only. Clean upstream closes are never counted because a normal WebSocket close handshake is indistinguishable at the TCP level; the feature defaults off.
- Release automation for tagged binaries, SHA256SUMS, and a multi-arch GHCR container image; manual workflow dispatch builds only and publishes nothing.

### Changed

- The opt-in admin profiling flag is named `admin.pprof` instead of `admin.pprof_enabled`; this is an unreleased configuration rename and no compatibility alias is provided.


## [0.3.0] - 2026-11-15

### Changed

- **Behavior change:** With the default empty `proxy.circuit_failure_statuses`, consecutive upstream 5xx responses now accumulate toward `proxy.circuit_failure_threshold` and open the circuit. They still do not mark the backend unhealthy or trigger status-based retries.
- The reverse proxy reuses response-copy buffers to reduce per-request allocation observed in the profile benchmark; request and response behavior is unchanged.

### Fixed

- Upstream 5xx responses no longer reset the consecutive circuit-failure count before being recorded. Unlisted 429/404 responses remain non-failures.
- A health check canceled while reloading settings no longer marks its backend unhealthy.

### Added

- SIGHUP reload of health-check path, interval, timeout, and healthy/unhealthy thresholds. Changed settings replace the checker loop without overlapping loops and preserve health flags for unchanged backends.
- Opt-in `admin.pprof_enabled` profiling handlers on the admin listener and a reproducible proxy profile benchmark.
- A Linux CI benchmark smoke test that runs `loadgen` through the proxy and checks request/error counts without performance thresholds.

## [0.2.1] - 2026-11-15

### Added

- Standard-library `cmd/loadgen` with bounded latency sampling and JSON/Markdown summaries.
- Reproducible Linux/macOS and Windows benchmark scripts for direct-backend and proxy strategy scenarios.
- `proxy.circuit_failure_statuses` to configure additional breaker failure statuses, with retries only for eligible requests before response commitment.
- Graceful tracking and force-close of upgraded tunnels when shutdown grace expires.
- Cumulative Prometheus latency buckets with `_sum`/`_count`, per-backend request/failure and circuit metrics, and a rate-limited counter.

### Changed

- Prometheus backend labels now use escaped `backend` values and stable backend ordering.
- Backend request counters include each upstream attempt; terminal transport errors no longer double-count backend failures.

## [0.2.0] - 2026-11-15

### Added

- Linux/macOS `SIGHUP` reload of backend URLs, weights and selection strategy. Unchanged backends keep their state (health, counters, circuit breaker) and in-flight requests are not interrupted. An invalid config is rejected and the running config is kept. Other settings (listen addresses, timeouts, health-check settings, rate limiting, logging) still require a restart.
- Integration tests for HTTP/1.1 upgrade handshakes and bidirectional byte echo through the proxy.

### Fixed

- `SIGHUP` terminated the process instead of reloading. It is now handled separately from the shutdown signals.
- `Upgrade` and `Connection` headers were stripped from every request, which broke WebSocket upgrades. They are now preserved for upgrade requests only; upgrade requests are never retried.
- The access-log response wrapper did not implement `http.Hijacker` and `http.Flusher`, which prevented upgrade tunnels.
- Backend lists held by the metrics and health-check components were read and written without synchronization.

## [0.1.1] - 2026-11-13

### Fixed

- The circuit breaker admitted unlimited concurrent probes in the half-open state; exactly one probe is now admitted and its slot is released on every exit path.
- Retries could start after the client's deadline, and requests with non-replayable bodies could be retried. Retries now require a replayable body and an uncommitted response, and respect the original request context.

### Changed

- **Breaking:** `rate_limit.trusted_proxy` (boolean) is replaced by `rate_limit.trusted_proxies`, a list of trusted IPs/CIDRs. `X-Forwarded-For` is only honored when the direct peer matches. Configurations using the old key must migrate.
- The admin listener defaults to `127.0.0.1:9090`; the Docker config binds `:9090` inside its network namespace.

### Added

- Fake backend modes for hanging, closing before headers, dropping mid-response, and slow responses.
- Regression tests for the issues above.

## [0.1.0] - 2026-11-12

### Added

- HTTP reverse proxy with request ID and forwarded-header handling.
- Round-robin, smooth weighted round-robin, least-connections, and IP-hash strategies.
- Periodic active health checks.
- Retries for GET, HEAD, and OPTIONS requests after upstream errors.
- Per-backend circuit breakers.
- Per-client-IP token-bucket rate limiting.
- YAML configuration with listen-address and log-level environment overrides.
- Admin-port `/status` JSON and `/metrics` Prometheus text endpoints.
- Graceful shutdown on termination signals.
- Docker images and a Docker Compose demo.

[Unreleased]: https://github.com/weaztoven/loadbear/compare/v0.2.0...HEAD
[0.2.0]: https://github.com/weaztoven/loadbear/compare/v0.1.1...v0.2.0
[0.1.1]: https://github.com/weaztoven/loadbear/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/weaztoven/loadbear/releases/tag/v0.1.0