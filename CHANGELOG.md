# Changelog

All notable changes to this project are documented here.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.7.0] - 2027-01-01

### Added
- Added host/path per-route backend pools with exact, wildcard (`*.domain`), and catch-all matching; within equal host specificity the longest normalized path prefix wins and remaining ties follow declaration order.
- Added optional `backends[].name` and top-level `routes` configuration keys; configurations without routes retain the v0.6.1 default-pool behavior unchanged.
- Added per-route balancing strategy overrides reusing the existing strategy validation and aliases.
- Added `loadbear_route_requests_total{route}` and `loadbear_route_no_match_total{reason}` metrics with bounded label values.
- Added `examples/config.routes.yaml` and a README routing section (precedence table, wildcard semantics, path normalization rules, 404 behavior, config reference rows).

## [0.6.1] - 2027-01-01

### Added
- Added cipher-suite labels to successful TLS handshake metrics using stdlib IANA cipher names.

### Changed
- TLS certificate and key paths are now checked for existence and readability during config load and reload validation.
- TLS handshake failure metrics now expose a bounded `version` label; cipher is not emitted for failures.

### Fixed
- TLS configuration validation errors now name the full key path, show the offending value, and state the fix (for example `proxy.tls.min_version: invalid "1.1", must be "1.2" or "1.3"`).

## [0.6.0] - 2027-01-01

### Added
- Added opt-in TLS termination with HTTP/2 and HTTP/1.1 ALPN, configurable minimum TLS version, HTTP-to-HTTPS 308 redirect, disk-backed certificate rotation, and zero-downtime SIGHUP certificate reload.
- Added bounded `loadbear_tls_handshakes_total` and `loadbear_tls_handshake_failures_total` metrics.
- Added `examples/config.tls.yaml` and README TLS documentation (configuration reference, certificate rotation, redirect behavior).

### Fixed
- Fixed TLS HTTP/2 listener negotiation on Go 1.24 by serving TLS listeners through `http.Server.ServeTLS`, which enables the stdlib HTTP/2 server configuration consistently across supported Go toolchains.

## [0.5.0] - 2027-01-01

### Added
- Added `weighted_round_robin` as an alias for `smooth_weighted_round_robin`, centralized strategy validation, trusted-XFF IP-hash coverage, and benchmarks for every strategy.
- Added opt-in passive health ejection for consecutive live dial, timeout, and 5xx failures with separate `passive_health` configuration.
- Added `proxy.request_timeout_budget`, a request-wide deadline covering all attempts and retry backoff while preserving existing retry defaults and semantics.
- Expanded observability with bounded status-class counters, in-flight requests, retry attempts, passive ejection and half-open counters, and passive ejection gauges.
- Added `/status` uptime and normalized-config SHA-256 identifier fields while preserving existing backend JSON fields.
- Added `FuzzConfigParse`, deterministic reload/health/proxy coverage tests, and benchmark coverage improvements.

### Changed
- Updated README quickstart, full config reference, strategy guidance, reload behavior, status field documentation, and complete metrics reference.
- Added weighted, Docker Compose, and Prometheus example assets.
- Backend metric labels now use deterministic SHA-256 URL-derived slugs, preserving series across reorder/add/remove reloads.
- Improved P5 coverage to 70.1% for `cmd/loadbear`, 90.4% for `internal/backend`, and 89.3% for `internal/health`.

### Fixed
- Stabilized reload cancellation assertions with deadline polling and removed bare test sleeps.
- Corrected concurrent reload config handling and race-safe P2/P3/P4 state synchronization.
- Removed P4 positional backend labels and nil-backend label numbering issues.

### Docs
- Documented P1-P5 features and v0.5.0 behavior in README, configuration examples, and Prometheus/Grafana integration guidance.
- Added a breaking-change migration note for Prometheus backend label changes.

### Removed
- No backward-incompatible runtime configuration removals in v0.5.0; existing v0.4.x keys remain compatible.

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

[Unreleased]: https://github.com/weaztoven/loadbear/compare/v0.5.0...HEAD
[0.5.0]: https://github.com/weaztoven/loadbear/compare/v0.4.3...v0.5.0
[0.2.0]: https://github.com/weaztoven/loadbear/compare/v0.1.1...v0.2.0
[0.1.1]: https://github.com/weaztoven/loadbear/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/weaztoven/loadbear/releases/tag/v0.1.0