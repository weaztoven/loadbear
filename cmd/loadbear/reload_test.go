package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weaztoven/loadbear/internal/backend"
	"github.com/weaztoven/loadbear/internal/balancer"
	"github.com/weaztoven/loadbear/internal/config"
	"github.com/weaztoven/loadbear/internal/health"
	"github.com/weaztoven/loadbear/internal/metrics"
	"github.com/weaztoven/loadbear/internal/proxy"
)

func stableBackendLabel(rawURL string) string {
	sum := sha256.Sum256([]byte(rawURL))
	return fmt.Sprintf("backend-%x", sum[:6])
}

func TestNewReloadManagerDefaultsNilLogger(t *testing.T) {
	cfg := reloadTestConfig("round_robin")
	handler := &proxy.Handler{}
	manager := newReloadManager("", cfg, handler, nil, nil)
	if manager.logger == nil {
		t.Fatal("nil logger was not defaulted")
	}
}

func TestSameHealthSettings(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	cfg := reloadTestConfig("round_robin", server)
	_, _, checker := newReloadTestManager(t, cfg, nil)
	if !sameHealthSettings(checker, cfg.Health) {
		t.Fatal("identical health settings did not match")
	}
	updated := cfg.Health
	updated.Path = "/changed"
	if sameHealthSettings(checker, updated) {
		t.Fatal("changed health settings matched")
	}
	updated = cfg.Health
	updated.Interval = config.YAMLDuration(time.Hour)
	if sameHealthSettings(checker, updated) {
		t.Fatal("changed health interval matched")
	}
	updated = cfg.Health
	updated.Timeout = config.YAMLDuration(time.Hour)
	if sameHealthSettings(checker, updated) {
		t.Fatal("changed health timeout matched")
	}
	updated = cfg.Health
	updated.HealthyThreshold++
	if sameHealthSettings(checker, updated) {
		t.Fatal("changed healthy threshold matched")
	}
	updated = cfg.Health
	updated.UnhealthyThreshold++
	if sameHealthSettings(checker, updated) {
		t.Fatal("changed unhealthy threshold matched")
	}
	if sameHealthSettings(nil, cfg.Health) {
		t.Fatal("nil checker matched health settings")
	}
}

func TestReloadFromFileAndStopHealthChecker(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "reload.yaml")
	data := fmt.Sprintf("listen: \":8080\"\nstrategy: round_robin\nbackends:\n  - url: %q\n    weight: 1\n", server.URL)
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	initial := reloadTestConfig("round_robin", server)
	manager, handler, checker := newReloadTestManager(t, initial, nil)
	manager.configPath = path
	if err := manager.ReloadFromFile(); err != nil {
		t.Fatalf("ReloadFromFile: %v", err)
	}
	if handler.StrategyName() != "round_robin" {
		t.Fatalf("reloaded strategy = %q", handler.StrategyName())
	}
	manager.StopHealthChecker()
	if manager.healthChecker != nil {
		t.Fatal("StopHealthChecker did not clear checker")
	}
	checker.Stop()

	if err := os.WriteFile(path, []byte("listen: \"\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := manager.ReloadFromFile(); err == nil {
		t.Fatal("ReloadFromFile accepted invalid config")
	}
}

func TestReloadAddsBackendWithCircuitAndPassiveDefaults(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	initial := reloadTestConfig("round_robin")
	initial.PassiveHealth.Enabled = false
	initial.Proxy.CircuitFailureThreshold = 7
	initial.Proxy.CircuitCooldown = config.YAMLDuration(time.Minute)
	manager, handler, _ := newReloadTestManager(t, initial, nil)

	updated := reloadTestConfig("least_connections", server)
	updated.Proxy.CircuitFailureThreshold = 7
	updated.Proxy.CircuitCooldown = config.YAMLDuration(time.Minute)
	updated.PassiveHealth.Enabled = true
	updated.PassiveHealth.FailureThreshold = 3
	updated.PassiveHealth.EjectionCooldown = config.YAMLDuration(time.Minute)
	if err := manager.Reload(updated); err != nil {
		t.Fatal(err)
	}
	current := handler.CurrentBackends()
	if len(current) != 1 {
		t.Fatalf("added backend count = %d", len(current))
	}
	if current[0].CircuitFailureThreshold != 7 || current[0].CircuitCooldown != time.Minute {
		t.Fatal("added backend did not receive circuit defaults")
	}
	if current[0].GetCircuitState() != backend.CircuitClosed {
		t.Fatalf("added backend circuit state = %s", current[0].GetCircuitState())
	}
}

func TestRouteReloadAddRemoveAndInvalidValidation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer server.Close()
	initial := reloadTestConfig("round_robin", server)
	initial.Backends[0].Name = "api"
	manager, handler, checker := newReloadTestManager(t, initial, nil)

	updated := reloadTestConfig("round_robin", server)
	updated.Backends[0].Name = "api"
	updated.Routes = []config.RouteConfig{{Name: "exact", Host: "api.example", Path: "/v1", Backends: []string{"api"}}}
	oldChecker := checker
	if err := manager.Reload(updated); err != nil {
		t.Fatal(err)
	}
	if manager.healthChecker != oldChecker {
		t.Fatal("route-only reload restarted the unchanged health checker")
	}
	req := httptest.NewRequest(http.MethodGet, "http://api.example/v1/test", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("route request status = %d", rec.Code)
	}
	if !strings.Contains(handler.MetricsText(), `loadbear_route_requests_total{route="exact"} 1`) {
		t.Fatalf("route metric missing:\n%s", handler.MetricsText())
	}

	invalid := reloadTestConfig("round_robin", server)
	invalid.Backends[0].Name = "api"
	invalid.Routes = []config.RouteConfig{{Name: "bad", Backends: []string{"missing"}}}
	if err := manager.Reload(invalid); err == nil {
		t.Fatal("invalid route reload unexpectedly succeeded")
	}
	req = httptest.NewRequest(http.MethodGet, "http://api.example/v1/test", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatal("failed route reload changed live route table")
	}

	removed := reloadTestConfig("round_robin", server)
	removed.Backends[0].Name = "api"
	if err := manager.Reload(removed); err != nil {
		t.Fatal(err)
	}
	if manager.healthChecker != oldChecker {
		t.Fatal("route removal restarted the unchanged health checker")
	}
	req = httptest.NewRequest(http.MethodGet, "http://anything.example/", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("route removal did not restore default pool: %d", rec.Code)
	}
	checker.Stop()
}

func TestReloadRejectsInvalidBackendAndFile(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	cfg := reloadTestConfig("round_robin", server)
	manager, _, _ := newReloadTestManager(t, cfg, nil)
	if err := manager.Reload(nil); err == nil {
		t.Fatal("nil reload config was accepted")
	}
	invalidBackend := reloadTestConfig("round_robin")
	invalidBackend.Backends = []config.BackendConfig{{URL: "http://", Weight: 1}}
	if err := manager.Reload(invalidBackend); err == nil {
		t.Fatal("invalid backend reload was accepted")
	}
	manager.configPath = filepath.Join(t.TempDir(), "missing.yaml")
	if err := manager.ReloadFromFile(); err == nil {
		t.Fatal("missing reload file was accepted")
	}
}

func TestDrainReloadSignals(t *testing.T) {
	signals := make(chan os.Signal, 3)
	signals <- os.Interrupt
	signals <- os.Interrupt
	drainReloadSignals(signals)
	select {
	case <-signals:
		t.Fatal("drainReloadSignals left buffered signals")
	default:
	}
	drainReloadSignals(nil)
}

func reloadTestConfig(strategy string, servers ...*httptest.Server) *config.Config {
	cfg := config.DefaultConfig()
	cfg.Strategy = strategy
	cfg.RateLimit.Enabled = false
	cfg.Backends = make([]config.BackendConfig, 0, len(servers))
	for _, server := range servers {
		cfg.Backends = append(cfg.Backends, config.BackendConfig{URL: server.URL, Weight: 1})
	}
	return &cfg
}

func newReloadTestManager(t *testing.T, cfg *config.Config, logger *slog.Logger) (*reloadManager, *proxy.Handler, *health.Checker) {
	t.Helper()
	backends := make([]*backend.Backend, 0, len(cfg.Backends))
	for _, item := range cfg.Backends {
		b, err := backend.New(item.URL, item.Weight)
		if err != nil {
			t.Fatal(err)
		}
		b.CircuitFailureThreshold = cfg.Proxy.CircuitFailureThreshold
		b.CircuitCooldown = cfg.Proxy.CircuitCooldown.Duration()
		backends = append(backends, b)
	}
	strategy, err := balancer.New(cfg.Strategy)
	if err != nil {
		t.Fatal(err)
	}
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	collector := metrics.New(backends)
	handler := proxy.NewHandler(cfg, logger, strategy, backends, collector)
	registry := make(map[string]*backend.Backend)
	for i, item := range cfg.Backends {
		if strings.TrimSpace(item.Name) != "" && i < len(backends) {
			registry[strings.TrimSpace(item.Name)] = backends[i]
		}
	}
	routes, err := proxy.NewRouteTable(cfg, registry)
	if err != nil {
		t.Fatal(err)
	}
	handler.SetRoutes(routes)
	checker := health.New(backends, cfg.Health.Path, cfg.Health.Interval.Duration(), cfg.Health.Timeout.Duration(),
		cfg.Health.HealthyThreshold, cfg.Health.UnhealthyThreshold, logger)
	manager := newReloadManager("", cfg, handler, checker, logger)
	t.Cleanup(func() {
		manager.mu.Lock()
		currentChecker := manager.healthChecker
		manager.mu.Unlock()
		if currentChecker != nil {
			currentChecker.Stop()
		}
		handler.StopBackground()
	})
	return manager, handler, checker
}

func TestRequestTimeoutBudgetReloadAppliesToHandler(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()
	initial := reloadTestConfig("round_robin", server)
	initial.Proxy.RequestTimeoutBudget = config.YAMLDuration(0)
	manager, handler, _ := newReloadTestManager(t, initial, nil)

	updated := reloadTestConfig("round_robin", server)
	updated.Proxy.RequestTimeoutBudget = config.YAMLDuration(30 * time.Millisecond)
	if err := manager.Reload(updated); err != nil {
		t.Fatal(err)
	}
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://proxy.test/", nil))
		result <- recorder
	}()
	select {
	case recorder := <-result:
		if recorder.Code != http.StatusGatewayTimeout {
			t.Fatalf("reloaded timeout budget status = %d; want 504", recorder.Code)
		}
	case <-time.After(time.Second):
		t.Fatal("reloaded timeout budget did not bound request")
	}
}

func TestPassiveHealthReloadUpdatesUnchangedBackendSettings(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	initial := reloadTestConfig("round_robin", server)
	initial.PassiveHealth.Enabled = true
	initial.PassiveHealth.FailureThreshold = 5
	initial.PassiveHealth.EjectionCooldown = config.YAMLDuration(time.Second)
	manager, handler, _ := newReloadTestManager(t, initial, nil)
	original := handler.CurrentBackends()[0]

	updated := reloadTestConfig("round_robin", server)
	updated.PassiveHealth.Enabled = true
	updated.PassiveHealth.FailureThreshold = 2
	updated.PassiveHealth.EjectionCooldown = config.YAMLDuration(time.Millisecond)
	if err := manager.Reload(updated); err != nil {
		t.Fatal(err)
	}
	reloaded := handler.CurrentBackends()[0]
	if reloaded != original {
		t.Fatal("passive health reload replaced an unchanged backend")
	}
	reloaded.RecordPassiveFailure()
	if reloaded.GetCircuitState() != backend.CircuitClosed {
		t.Fatal("first passive failure opened circuit before updated threshold")
	}
	reloaded.RecordPassiveFailure()
	if reloaded.GetCircuitState() != backend.CircuitOpen {
		t.Fatalf("circuit state after updated passive threshold = %s; want open", reloaded.GetCircuitState())
	}
}

func TestReloadAddsRemovesAndPreservesUnchangedBackendState(t *testing.T) {
	servers := make([]*httptest.Server, 4)
	for i := range servers {
		servers[i] = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprint(w, "ok")
		}))
		defer servers[i].Close()
	}
	initial := reloadTestConfig("round_robin", servers[0], servers[1])
	manager, handler, _ := newReloadTestManager(t, initial, nil)
	original := handler.CurrentBackends()[0]
	original.SetHealthy(false)
	original.TotalRequests.Add(7)
	original.CircuitFailureThreshold = 1
	original.RecordFailure()
	original.CurrentWeight.Store(12)

	updated := reloadTestConfig("smooth_weighted_round_robin", servers[0], servers[2])
	updated.Backends[0].Weight = 3
	if err := manager.Reload(updated); err != nil {
		t.Fatal(err)
	}
	current := handler.CurrentBackends()
	if len(current) != 2 || current[0] != original {
		t.Fatalf("reload did not preserve the unchanged backend: %#v", current)
	}
	if original.IsHealthy() || original.TotalRequests.Load() != 7 ||
		original.GetCircuitState() != backend.CircuitOpen || original.GetWeight() != 3 {
		t.Fatalf("unchanged backend state was not preserved or weight updated: healthy=%v requests=%d circuit=%s weight=%d",
			original.IsHealthy(), original.TotalRequests.Load(), original.GetCircuitState(), original.GetWeight())
	}
	if original.CurrentWeight.Load() != 0 {
		t.Fatalf("weighted balancer state = %d, want reset to 0", original.CurrentWeight.Load())
	}
	if handler.StrategyName() != "smooth_weighted_round_robin" {
		t.Fatalf("strategy after reload = %q", handler.StrategyName())
	}
	metricText := handler.MetricsText()
	if len(handler.Status()) != 2 ||
		!strings.Contains(metricText, fmt.Sprintf(`loadbear_backend_requests_total{backend="%s"}`, stableBackendLabel(servers[0].URL))) ||
		!strings.Contains(metricText, fmt.Sprintf(`loadbear_backend_requests_total{backend="%s"}`, stableBackendLabel(servers[2].URL))) ||
		strings.Contains(metricText, servers[1].URL) {
		t.Fatal("status and metrics did not reflect the reloaded backend set")
	}

	replacement := reloadTestConfig("least_connections", servers[2], servers[3])
	if err := manager.Reload(replacement); err != nil {
		t.Fatal(err)
	}
	current = handler.CurrentBackends()
	if len(current) != 2 || current[0] == original || current[0].URL.String() != servers[2].URL ||
		current[1].URL.String() != servers[3].URL {
		t.Fatalf("whole-list replacement produced unexpected backend set: %#v", current)
	}
}

func TestInvalidReloadKeepsOldBackendListServing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "old backend")
	}))
	defer server.Close()
	initial := reloadTestConfig("round_robin", server)
	manager, handler, _ := newReloadTestManager(t, initial, nil)
	original := handler.CurrentBackends()[0]
	invalidConfigs := map[string]*config.Config{
		"duplicate URLs": reloadTestConfig("round_robin", server, server),
		"zero backends":  reloadTestConfig("round_robin"),
		"unknown strategy": func() *config.Config {
			cfg := reloadTestConfig("unknown", server)
			return cfg
		}(),
		"bad weight": func() *config.Config {
			cfg := reloadTestConfig("round_robin", server)
			cfg.Backends[0].Weight = 0
			return cfg
		}(),
	}
	for name, invalid := range invalidConfigs {
		if err := manager.Reload(invalid); err == nil {
			t.Errorf("%s reload unexpectedly succeeded", name)
		}
		if current := handler.CurrentBackends(); len(current) != 1 || current[0] != original {
			t.Fatalf("%s reload changed the active backend list: %#v", name, current)
		}
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://proxy.test/", nil))
	if recorder.Code != http.StatusOK || recorder.Body.String() != "old backend" {
		t.Fatalf("old backend did not continue serving: status=%d body=%q", recorder.Code, recorder.Body.String())
	}
}

func TestRemovedBackendFinishesInflightRequest(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	removed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		started <- struct{}{}
		<-release
		_, _ = fmt.Fprint(w, "finished")
	}))
	defer removed.Close()
	stable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "stable")
	}))
	defer stable.Close()
	initial := reloadTestConfig("round_robin", removed)
	manager, handler, _ := newReloadTestManager(t, initial, nil)
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://proxy.test/", nil))
		result <- recorder
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("in-flight request did not reach removed backend")
	}
	if err := manager.Reload(reloadTestConfig("round_robin", stable)); err != nil {
		t.Fatal(err)
	}
	close(release)
	select {
	case recorder := <-result:
		if recorder.Code != http.StatusOK || recorder.Body.String() != "finished" {
			t.Fatalf("in-flight request result = %d %q", recorder.Code, recorder.Body.String())
		}
	case <-time.After(time.Second):
		t.Fatal("in-flight request did not finish")
	}
}

func TestConcurrentRequestsDuringRepeatedReloads(t *testing.T) {
	servers := make([]*httptest.Server, 3)
	var hits [3]atomic.Int32
	for i := range servers {
		index := i
		servers[i] = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits[index].Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer servers[i].Close()
	}
	initial := reloadTestConfig("round_robin", servers[0], servers[1])
	manager, handler, _ := newReloadTestManager(t, initial, nil)
	var wg sync.WaitGroup
	errs := make(chan int, 100)
	for i := 0; i < cap(errs); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://proxy.test/", nil))
			if recorder.Code != http.StatusOK {
				errs <- recorder.Code
			}
		}()
	}
	for i := 0; i < 30; i++ {
		strategy := []string{"round_robin", "smooth_weighted_round_robin", "least_connections", "ip_hash"}[i%4]
		serversInSet := []*httptest.Server{servers[0], servers[1+i%2]}
		if err := manager.Reload(reloadTestConfig(strategy, serversInSet...)); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
	close(errs)
	for code := range errs {
		t.Errorf("concurrent request returned status %d", code)
	}
	if hits[0].Load() == 0 {
		t.Fatal("stable backend was never selected")
	}
}

func TestHealthCheckerTracksReloadedBackendsAndStops(t *testing.T) {
	var hits [3]atomic.Int32
	servers := make([]*httptest.Server, 3)
	for i := range servers {
		index := i
		servers[i] = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits[index].Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer servers[i].Close()
	}
	initial := reloadTestConfig("round_robin", servers[0], servers[1])
	initial.Health.Interval = config.YAMLDuration(2 * time.Millisecond)
	manager, _, checker := newReloadTestManager(t, initial, nil)
	checker.Start()
	waitReloadCondition(t, time.Second, func() bool {
		return hits[0].Load() > 0 && hits[1].Load() > 0
	})
	updated := reloadTestConfig("round_robin", servers[0], servers[2])
	updated.Health = initial.Health
	if err := manager.Reload(updated); err != nil {
		t.Fatal(err)
	}
	waitReloadCondition(t, time.Second, func() bool { return hits[2].Load() > 0 })
	removedHits := hits[1].Load()
	timer := time.NewTimer(20 * time.Millisecond)
	<-timer.C
	if got := hits[1].Load(); got != removedHits {
		t.Fatalf("health checker continued probing removed backend: %d -> %d", removedHits, got)
	}
	checker.Stop()
}

func TestReloadHealthIntervalTakesEffect(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	initial := reloadTestConfig("round_robin", server)
	initial.Health.Interval = config.YAMLDuration(time.Hour)
	manager, _, oldChecker := newReloadTestManager(t, initial, nil)
	oldChecker.Start()

	updated := reloadTestConfig("round_robin", server)
	updated.Health = initial.Health
	updated.Health.Interval = config.YAMLDuration(5 * time.Millisecond)
	if err := manager.Reload(updated); err != nil {
		t.Fatal(err)
	}
	if manager.healthChecker == oldChecker {
		t.Fatal("health interval change kept the old checker")
	}
	waitReloadCondition(t, time.Second, func() bool { return hits.Load() > 0 })
	if manager.healthChecker.Interval != 5*time.Millisecond {
		t.Fatalf("reloaded interval = %s, want 5ms", manager.healthChecker.Interval)
	}
}

func TestReloadHealthPathAndThresholdsTakeEffect(t *testing.T) {
	var status atomic.Int32
	status.Store(http.StatusServiceUnavailable)
	var oldPathHits atomic.Int32
	var readyPathHits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/old" {
			oldPathHits.Add(1)
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.URL.Path == "/ready" {
			readyPathHits.Add(1)
			w.WriteHeader(int(status.Load()))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	initial := reloadTestConfig("round_robin", server)
	initial.Health.Path = "/old"
	initial.Health.Interval = config.YAMLDuration(time.Hour)
	initial.Health.HealthyThreshold = 2
	initial.Health.UnhealthyThreshold = 2
	manager, handler, oldChecker := newReloadTestManager(t, initial, nil)
	oldChecker.Start()
	b := handler.CurrentBackends()[0]

	updated := reloadTestConfig("round_robin", server)
	updated.Health = initial.Health
	updated.Health.Path = "/ready"
	updated.Health.Interval = config.YAMLDuration(5 * time.Millisecond)
	updated.Health.HealthyThreshold = 1
	updated.Health.UnhealthyThreshold = 1
	if err := manager.Reload(updated); err != nil {
		t.Fatal(err)
	}
	waitReloadCondition(t, time.Second, func() bool {
		return readyPathHits.Load() > 0 && !b.IsHealthy()
	})
	status.Store(http.StatusOK)
	waitReloadCondition(t, time.Second, b.IsHealthy)
	if oldPathHits.Load() != 0 {
		t.Fatalf("old health path was checked %d times after reload", oldPathHits.Load())
	}
}

func TestInvalidHealthReloadKeepsOldCheckerRunning(t *testing.T) {
	var oldPathHits atomic.Int32
	var newPathHits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/old":
			oldPathHits.Add(1)
			w.WriteHeader(http.StatusOK)
		case "/new":
			newPathHits.Add(1)
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	initial := reloadTestConfig("round_robin", server)
	initial.Health.Path = "/old"
	initial.Health.Interval = config.YAMLDuration(5 * time.Millisecond)
	var output bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&output, nil))
	manager, _, oldChecker := newReloadTestManager(t, initial, logger)
	oldChecker.Start()
	waitReloadCondition(t, time.Second, func() bool { return oldPathHits.Load() > 0 })
	oldHits := oldPathHits.Load()

	invalid := reloadTestConfig("round_robin", server)
	invalid.Health = initial.Health
	invalid.Health.Path = "/new"
	invalid.Health.Timeout = 0
	if err := manager.Reload(invalid); err == nil || !strings.Contains(err.Error(), "health.timeout") {
		t.Fatalf("invalid health reload error = %v; want health.timeout validation error", err)
	}
	if manager.healthChecker != oldChecker || oldChecker.Path != "/old" {
		t.Fatal("invalid health reload replaced or modified the running checker")
	}
	waitReloadCondition(t, time.Second, func() bool { return oldPathHits.Load() > oldHits })
	if newPathHits.Load() != 0 || !strings.Contains(output.String(), "health.timeout") {
		t.Fatalf("invalid reload changed path or omitted field error: new-path hits=%d logs=%q",
			newPathHits.Load(), output.String())
	}
}

func TestHealthReloadCancelsInflightCheckWithoutChangingBackendHealth(t *testing.T) {
	started := make(chan struct{}, 1)
	var inFlight atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/old" {
			inFlight.Add(1)
			defer inFlight.Add(-1)
			select {
			case started <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	initial := reloadTestConfig("round_robin", server)
	initial.Health.Path = "/old"
	initial.Health.Interval = config.YAMLDuration(2 * time.Millisecond)
	initial.Health.Timeout = config.YAMLDuration(time.Second)
	initial.Health.UnhealthyThreshold = 1
	manager, handler, checker := newReloadTestManager(t, initial, nil)
	checker.Start()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("old checker did not start an in-flight health check")
	}

	updated := reloadTestConfig("round_robin", server)
	updated.Health = initial.Health
	updated.Health.Path = "/new"
	updated.Health.Interval = config.YAMLDuration(time.Hour)
	if err := manager.Reload(updated); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for time.Now().Before(deadline) {
		if inFlight.Load() == 0 {
			break
		}
		<-ticker.C
	}
	if got := inFlight.Load(); got != 0 {
		t.Fatalf("in-flight old health check remained active after reload: %d", got)
	}
	if !handler.CurrentBackends()[0].IsHealthy() {
		t.Fatal("cancelled health check marked the unchanged backend unhealthy")
	}
}

func TestRepeatedHealthReloadsStopOldCheckers(t *testing.T) {
	var active atomic.Int32
	var maxActive atomic.Int32
	started := make(chan struct{}, 20)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current := active.Add(1)
		for current > maxActive.Load() && !maxActive.CompareAndSwap(maxActive.Load(), current) {
		}
		defer active.Add(-1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	}))
	defer server.Close()
	initial := reloadTestConfig("round_robin", server)
	initial.Health.Interval = config.YAMLDuration(2 * time.Millisecond)
	initial.Health.Timeout = config.YAMLDuration(time.Second)
	manager, _, checker := newReloadTestManager(t, initial, nil)
	checker.Start()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("initial health loop did not start")
	}

	for _, interval := range []time.Duration{4, 6, 8} {
		oldChecker := manager.healthChecker
		updated := reloadTestConfig("round_robin", server)
		updated.Health = initial.Health
		updated.Health.Interval = config.YAMLDuration(interval * time.Millisecond)
		if err := manager.Reload(updated); err != nil {
			t.Fatal(err)
		}
		if manager.healthChecker == oldChecker {
			t.Fatal("health settings reload reused the stopped checker")
		}
		oldChecker.Stop()
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("replacement health loop did not start")
		}
	}
	if got := maxActive.Load(); got > 1 {
		t.Fatalf("overlapping health checks across reloads = %d, want at most 1", got)
	}
}

func TestConcurrentHealthSettingsReloadsAreSafe(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	initial := reloadTestConfig("round_robin", server)
	initial.Health.Interval = config.YAMLDuration(time.Hour)
	manager, _, checker := newReloadTestManager(t, initial, nil)
	checker.Start()

	const workers = 8
	var group sync.WaitGroup
	errs := make(chan error, workers)
	for worker := 0; worker < workers; worker++ {
		worker := worker
		group.Add(1)
		go func() {
			defer group.Done()
			for i := 0; i < 5; i++ {
				updated := reloadTestConfig("round_robin", server)
				updated.Health.Path = fmt.Sprintf("/health/%d/%d", worker, i)
				updated.Health.Interval = config.YAMLDuration(time.Duration(worker+i+1) * time.Millisecond)
				if err := manager.Reload(updated); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	group.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent health reload failed: %v", err)
	}
	if strings.HasPrefix(manager.healthChecker.Path, "/health/") == false ||
		manager.healthChecker.Interval <= 0 {
		t.Fatalf("final checker does not use a reloaded config: path=%q interval=%s",
			manager.healthChecker.Path, manager.healthChecker.Interval)
	}
}

func waitReloadCondition(t *testing.T, timeout time.Duration, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		<-ticker.C
	}
	if !condition() {
		t.Fatal("condition was not met before timeout")
	}
}
