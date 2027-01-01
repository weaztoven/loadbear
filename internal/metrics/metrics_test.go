package metrics_test

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weaztoven/loadbear/internal/backend"
	"github.com/weaztoven/loadbear/internal/balancer"
	"github.com/weaztoven/loadbear/internal/config"
	"github.com/weaztoven/loadbear/internal/metrics"
	"github.com/weaztoven/loadbear/internal/proxy"
)

func stableBackendLabel(rawURL string) string {
	sum := sha256.Sum256([]byte(rawURL))
	return fmt.Sprintf("backend-%x", sum[:6])
}

func TestMetricsSnapshotAndPrometheusOutput(t *testing.T) {
	b, err := backend.New("http://127.0.0.1:8081", 1)
	if err != nil {
		t.Fatal(err)
	}
	b.IncrementActive()
	collector := metrics.New([]*backend.Backend{b, nil})
	collector.RecordRequest(b, http.StatusOK, 8*time.Millisecond)
	collector.RecordRequest(b, http.StatusInternalServerError, 20*time.Second)
	collector.RecordRequest(nil, http.StatusServiceUnavailable, 5*time.Millisecond)

	snapshot := collector.Snapshot()
	if len(snapshot) != 1 {
		t.Fatalf("snapshot length = %d; want 1", len(snapshot))
	}
	item := snapshot[0]
	if item.URL != b.URL.String() || item.Name != b.Name || !item.Healthy ||
		item.ActiveConnections != 1 || item.TotalRequests != 2 ||
		item.TotalFailures != 1 || item.CircuitState != string(backend.CircuitClosed) {
		t.Fatalf("unexpected snapshot: %+v", item)
	}
	text := collector.PrometheusText()
	for _, metric := range []string{
		"loadbear_requests_total 3",
		"loadbear_failures_total 2",
		"loadbear_request_latency_seconds_bucket{le=\"0.01\"} 2",
		"loadbear_request_latency_seconds_bucket{le=\"+Inf\"} 3",
		"loadbear_request_latency_seconds_sum 20.013",
		"loadbear_request_latency_seconds_count 3",
		fmt.Sprintf(`loadbear_backend_up{backend="%s"} 1`, stableBackendLabel("http://127.0.0.1:8081")),
		fmt.Sprintf(`loadbear_backend_active_connections{backend="%s"} 1`, stableBackendLabel("http://127.0.0.1:8081")),
	} {
		if !strings.Contains(text, metric) {
			t.Errorf("Prometheus output missing %q:\n%s", metric, text)
		}
	}
}

func TestPrometheusHistogramIsCumulativeAndIncludesSumAndCount(t *testing.T) {
	b, err := backend.New("http://127.0.0.1:8081", 1)
	if err != nil {
		t.Fatal(err)
	}
	b.IncrementActive()
	collector := metrics.New([]*backend.Backend{b})
	collector.RecordRequest(b, http.StatusOK, 8*time.Millisecond)
	collector.RecordRequest(b, http.StatusInternalServerError, 20*time.Second)
	collector.RecordRequest(nil, http.StatusServiceUnavailable, 5*time.Millisecond)
	collector.RecordTunnelOpened(b)
	collector.RecordTunnelClosed(b, "upstream_error", 75*time.Second)
	got := collector.PrometheusText()
	for _, metric := range []string{
		"loadbear_requests_total 3",
		`loadbear_requests_by_status_total{status="2xx"} 1`,
		`loadbear_requests_by_status_total{status="5xx"} 2`,
		"loadbear_request_latency_seconds_bucket{le=\"+Inf\"} 3",
		"loadbear_request_latency_seconds_sum 20.013",
		"loadbear_request_latency_seconds_count 3",
		fmt.Sprintf(`loadbear_backend_up{backend="%s"} 1`, stableBackendLabel("http://127.0.0.1:8081")),
		fmt.Sprintf(`loadbear_backend_requests_total{backend="%s"} 2`, stableBackendLabel("http://127.0.0.1:8081")),
		fmt.Sprintf(`loadbear_backend_ejected{backend="%s"} 0`, stableBackendLabel("http://127.0.0.1:8081")),
		fmt.Sprintf(`loadbear_tunnel_closed_total{backend="%s",reason="upstream_error"} 1`, stableBackendLabel("http://127.0.0.1:8081")),
	} {
		if !strings.Contains(got, metric) {
			t.Fatalf("Prometheus output missing %q:\n%s", metric, got)
		}
	}
}

func TestPrometheusLabelsUseFullBackendURL(t *testing.T) {
	b, err := backend.New("http://127.0.0.1:8081", 1)
	if err != nil {
		t.Fatal(err)
	}
	b.URL.Path = "/api"
	text := metrics.New([]*backend.Backend{b}).PrometheusText()
	if !strings.Contains(text, fmt.Sprintf(`loadbear_backend_up{backend="%s"} 1`, stableBackendLabel(b.URL.String()))) ||
		strings.Contains(text, "127.0.0.1:8081") {
		t.Fatalf("backend metric uses raw URL label:\n%s", text)
	}
}

func TestPrometheusOutputTracksBackendReloads(t *testing.T) {
	removed, err := backend.New("http://127.0.0.1:8081", 1)
	if err != nil {
		t.Fatal(err)
	}
	remaining, err := backend.New("http://127.0.0.1:8082", 1)
	if err != nil {
		t.Fatal(err)
	}
	collector := metrics.New([]*backend.Backend{remaining, removed})
	collector.RecordTunnelOpened(removed)
	before := collector.PrometheusText()
	if !strings.Contains(before, fmt.Sprintf(`loadbear_backend_requests_total{backend="%s"}`, stableBackendLabel("http://127.0.0.1:8082"))) &&
		!strings.Contains(before, fmt.Sprintf(`loadbear_backend_requests_total{backend="%s"}`, stableBackendLabel("http://127.0.0.1:8081"))) {
		t.Fatalf("initial output missing backend request series:\n%s", before)
	}
	collector.SetBackends([]*backend.Backend{remaining})
	after := collector.PrometheusText()
	if !strings.Contains(after, fmt.Sprintf(`loadbear_backend_requests_total{backend="%s"}`, stableBackendLabel("http://127.0.0.1:8082"))) ||
		strings.Contains(after, "127.0.0.1:8081") ||
		strings.Contains(after, stableBackendLabel("http://127.0.0.1:8081")) {
		t.Fatalf("output did not reflect backend reload:\n%s", after)
	}
	collector.RecordTunnelClosed(removed, "upstream_closed", time.Second)
	afterClose := collector.PrometheusText()
	if strings.Contains(afterClose, "127.0.0.1:8081") ||
		!strings.Contains(afterClose, "loadbear_active_tunnels 0") {
		t.Fatalf("removed tunnel reappeared after cleanup:\n%s", afterClose)
	}
}

func TestPrometheusCircuitStateValues(t *testing.T) {
	closed, err := backend.New("http://127.0.0.1:8081", 1)
	if err != nil {
		t.Fatal(err)
	}
	open, err := backend.New("http://127.0.0.1:8082", 1)
	if err != nil {
		t.Fatal(err)
	}
	open.CircuitFailureThreshold = 1
	open.RecordFailure()
	halfOpen, err := backend.New("http://127.0.0.1:8083", 1)
	if err != nil {
		t.Fatal(err)
	}
	halfOpen.CircuitState = backend.CircuitOpen
	halfOpen.CircuitOpenedAt = time.Now().Add(-time.Hour)
	halfOpen.CircuitCooldown = time.Minute
	if allowed, probe := halfOpen.AllowRequestWithProbe(); !allowed || !probe {
		t.Fatal("expected expired open circuit to admit its half-open probe")
	}

	text := metrics.New([]*backend.Backend{closed, open, halfOpen}).PrometheusText()
	for _, line := range []string{
		fmt.Sprintf(`loadbear_circuit_state{backend="%s"} 0`, stableBackendLabel("http://127.0.0.1:8081")),
		fmt.Sprintf(`loadbear_circuit_state{backend="%s"} 1`, stableBackendLabel("http://127.0.0.1:8082")),
		fmt.Sprintf(`loadbear_circuit_state{backend="%s"} 2`, stableBackendLabel("http://127.0.0.1:8083")),
	} {
		if !strings.Contains(text, line) {
			t.Errorf("Prometheus output missing %q:\n%s", line, text)
		}
	}
}

func TestPrometheusTunnelMetricsAndReasons(t *testing.T) {
	b, err := backend.New("http://127.0.0.1:8081", 1)
	if err != nil {
		t.Fatal(err)
	}
	collector := metrics.New([]*backend.Backend{b})
	reasons := []string{"client_closed", "upstream_closed", "upstream_error", "shutdown_forced", "unknown"}
	durations := []time.Duration{time.Second, 5 * time.Second, 15 * time.Second, time.Minute, time.Hour}
	for i, reason := range reasons {
		collector.RecordTunnelOpened(b)
		collector.RecordTunnelClosed(b, reason, durations[i])
	}
	text := collector.PrometheusText()
	for _, line := range []string{
		"loadbear_active_tunnels 0",
		fmt.Sprintf(`loadbear_backend_active_tunnels{backend="%s"} 0`, stableBackendLabel("http://127.0.0.1:8081")),
		`loadbear_tunnel_duration_seconds_bucket{le="1"} 1`,
		`loadbear_tunnel_duration_seconds_bucket{le="5"} 2`,
		`loadbear_tunnel_duration_seconds_bucket{le="15"} 3`,
		`loadbear_tunnel_duration_seconds_bucket{le="60"} 4`,
		`loadbear_tunnel_duration_seconds_bucket{le="3600"} 5`,
		"loadbear_tunnel_duration_seconds_bucket{le=\"+Inf\"} 5",
		"loadbear_tunnel_duration_seconds_sum 3681",
		"loadbear_tunnel_duration_seconds_count 5",
		fmt.Sprintf(`loadbear_tunnel_closed_total{backend="%s",reason="client_closed"} 1`, stableBackendLabel("http://127.0.0.1:8081")),
		fmt.Sprintf(`loadbear_tunnel_closed_total{backend="%s",reason="upstream_closed"} 1`, stableBackendLabel("http://127.0.0.1:8081")),
		fmt.Sprintf(`loadbear_tunnel_closed_total{backend="%s",reason="upstream_error"} 1`, stableBackendLabel("http://127.0.0.1:8081")),
		fmt.Sprintf(`loadbear_tunnel_closed_total{backend="%s",reason="shutdown_forced"} 1`, stableBackendLabel("http://127.0.0.1:8081")),
		fmt.Sprintf(`loadbear_tunnel_closed_total{backend="%s",reason="unknown"} 1`, stableBackendLabel("http://127.0.0.1:8081")),
	} {
		if !strings.Contains(text, line) {
			t.Errorf("Prometheus output missing %q:\n%s", line, text)
		}
	}
	t.Log(text)
}

func TestConcurrentPrometheusUpdatesAndBackendSwaps(t *testing.T) {
	first, err := backend.New("http://127.0.0.1:8081", 1)
	if err != nil {
		t.Fatal(err)
	}
	second, err := backend.New("http://127.0.0.1:8082", 1)
	if err != nil {
		t.Fatal(err)
	}
	collector := metrics.New([]*backend.Backend{first, second})
	const workers = 8
	const updates = 100
	var group sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		group.Add(1)
		go func(worker int) {
			defer group.Done()
			for i := 0; i < updates; i++ {
				target := first
				if (worker+i)%2 == 0 {
					target = second
				}
				collector.RecordRequest(target, http.StatusOK, time.Millisecond)
				collector.RecordTunnelOpened(target)
				collector.RecordTunnelClosed(target, "client_closed", time.Millisecond)
				if i%10 == 0 {
					collector.RecordRateLimited()
				}
				if i%5 == 0 {
					collector.SetBackends([]*backend.Backend{first, second})
				}
			}
		}(worker)
	}
	group.Wait()
	text := collector.PrometheusText()
	if !strings.Contains(text, fmt.Sprintf("loadbear_requests_total %d", workers*updates)) ||
		!strings.Contains(text, fmt.Sprintf("loadbear_rate_limited_total %d", workers*((updates+9)/10))) ||
		!strings.Contains(text, "loadbear_active_tunnels 0") {
		t.Fatalf("concurrent metrics totals incorrect:\n%s", text)
	}
}

func TestStableBackendLabelsSurviveOrderAndReload(t *testing.T) {
	first, _ := backend.New("http://127.0.0.1:8081", 1)
	second, _ := backend.New("http://127.0.0.1:8082", 1)
	collector := metrics.New([]*backend.Backend{first, second})
	before := collector.PrometheusText()
	firstLabel := stableBackendLabel(first.URL.String())
	secondLabel := stableBackendLabel(second.URL.String())
	if !strings.Contains(before, fmt.Sprintf(`loadbear_backend_up{backend="%s"} 1`, firstLabel)) ||
		!strings.Contains(before, fmt.Sprintf(`loadbear_backend_up{backend="%s"} 1`, secondLabel)) {
		t.Fatalf("stable labels missing:\n%s", before)
	}
	collector.SetBackends([]*backend.Backend{second, first})
	reordered := collector.PrometheusText()
	if !strings.Contains(reordered, fmt.Sprintf(`loadbear_backend_up{backend="%s"} 1`, firstLabel)) ||
		!strings.Contains(reordered, fmt.Sprintf(`loadbear_backend_up{backend="%s"} 1`, secondLabel)) {
		t.Fatalf("labels changed after reorder:\n%s", reordered)
	}
	collector.SetBackends([]*backend.Backend{second})
	afterRemoval := collector.PrometheusText()
	if !strings.Contains(afterRemoval, fmt.Sprintf(`loadbear_backend_up{backend="%s"} 1`, secondLabel)) ||
		strings.Contains(afterRemoval, firstLabel) {
		t.Fatalf("stable labels or removed backend incorrect:\n%s", afterRemoval)
	}
}

func TestTLSHandshakeMetrics(t *testing.T) {
	collector := metrics.New(nil)
	collector.RecordTLSHandshake(0x0303, tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256)
	collector.RecordTLSHandshake(0x0304, tls.TLS_AES_128_GCM_SHA256)
	collector.RecordTLSHandshakeFailure()
	text := collector.PrometheusText()
	for _, metric := range []string{
		`loadbear_tls_handshakes_total{version="tls1.2",cipher_suite="TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256"} 1`,
		`loadbear_tls_handshakes_total{version="tls1.3",cipher_suite="TLS_AES_128_GCM_SHA256"} 1`,
		`loadbear_tls_handshake_failures_total{version="unknown"} 1`,
	} {
		if !strings.Contains(text, metric) {
			t.Errorf("TLS metrics missing %q:\n%s", metric, text)
		}
	}
}

func TestRouteMetricsBoundedLabels(t *testing.T) {
	collector := metrics.New(nil)
	collector.SetRouteNames([]string{"api", "admin"})
	collector.RecordRouteRequest("api")
	collector.RecordRouteRequest("api")
	collector.RecordRouteRequest("admin")
	collector.RecordRouteNoMatch("no_match")
	text := collector.PrometheusText()
	for _, metric := range []string{
		`loadbear_route_requests_total{route="api"} 2`,
		`loadbear_route_requests_total{route="admin"} 1`,
		`loadbear_route_no_match_total{reason="no_match"} 1`,
	} {
		if !strings.Contains(text, metric) {
			t.Errorf("route metrics missing %q:\n%s", metric, text)
		}
	}
	if strings.Contains(text, "198.51.100") || strings.Contains(text, "route=/") {
		t.Fatalf("route metrics contain raw host/path:\n%s", text)
	}
}

func TestP4MetricsNamesAndCounters(t *testing.T) {
	b, err := backend.New("http://127.0.0.1:8081", 1)
	if err != nil {
		t.Fatal(err)
	}
	b.ConfigurePassiveHealth(true, 1, time.Minute)
	collector := metrics.New([]*backend.Backend{b})
	collector.BeginRequest()
	collector.RecordObservation(http.StatusAccepted, time.Millisecond, false)
	collector.RecordRetryAttempt()
	collector.RecordPassiveEjection()
	collector.RecordPassiveHalfOpen()
	collector.EndRequest()
	if b.RecordPassiveFailure() != true {
		t.Fatal("expected passive ejection transition")
	}
	text := collector.PrometheusText()
	for _, metric := range []string{
		`loadbear_requests_by_status_total{status="2xx"} 1`,
		"loadbear_inflight_requests 0",
		"loadbear_retry_attempts_total 1",
		"loadbear_passive_ejections_total 1",
		"loadbear_passive_half_open_admissions_total 1",
		fmt.Sprintf(`loadbear_backend_ejected{backend="%s"} 1`, stableBackendLabel("http://127.0.0.1:8081")),
	} {
		if !strings.Contains(text, metric) {
			t.Errorf("metrics output missing %q:\n%s", metric, text)
		}
	}
}

func TestStatusJSONAndMetricsHTTPEndpoints(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer server.Close()
	b, err := backend.New(server.URL, 2)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.RateLimit.Enabled = false
	strategy, err := balancer.New(cfg.Strategy)
	if err != nil {
		t.Fatal(err)
	}
	collector := metrics.New([]*backend.Backend{b})
	handler := proxy.NewHandler(&cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), strategy, []*backend.Backend{b}, collector)
	defer handler.StopBackground()

	status := httptest.NewRecorder()
	handler.StatusEndpoint(status, httptest.NewRequest(http.MethodGet, "/status", nil))
	if status.Code != http.StatusOK || status.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("status endpoint headers/code = %d %#v", status.Code, status.Header())
	}
	var document struct {
		Backends      []map[string]any `json:"backends"`
		UptimeSeconds float64          `json:"uptime_seconds"`
		ConfigID      string           `json:"config_id"`
	}
	if err := json.Unmarshal(status.Body.Bytes(), &document); err != nil {
		t.Fatal(err)
	}
	if len(document.Backends) != 1 {
		t.Fatalf("status backend count = %d", len(document.Backends))
	}
	if document.UptimeSeconds < 0 {
		t.Fatalf("status uptime = %f; want non-negative", document.UptimeSeconds)
	}
	if len(document.ConfigID) != 64 {
		t.Fatalf("status config_id length = %d; want 64-char SHA-256", len(document.ConfigID))
	}
	for _, key := range []string{"url", "healthy", "active_connections", "total_requests", "total_failures", "circuit_state"} {
		if _, ok := document.Backends[0][key]; !ok {
			t.Errorf("status JSON missing %q: %#v", key, document.Backends[0])
		}
	}

	metricsResponse := httptest.NewRecorder()
	handler.MetricsEndpoint(metricsResponse, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if metricsResponse.Code != http.StatusOK ||
		!strings.HasPrefix(metricsResponse.Header().Get("Content-Type"), "text/plain") ||
		!strings.Contains(metricsResponse.Body.String(), "loadbear_requests_total") {
		t.Fatalf("metrics endpoint = %d %#v %q", metricsResponse.Code, metricsResponse.Header(), metricsResponse.Body.String())
	}
}
