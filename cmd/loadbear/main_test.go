package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/weaztoven/loadbear/internal/backend"
	"github.com/weaztoven/loadbear/internal/balancer"
	"github.com/weaztoven/loadbear/internal/config"
	"github.com/weaztoven/loadbear/internal/metrics"
	"github.com/weaztoven/loadbear/internal/proxy"
)

func TestRecoverMiddlewareReturnsInternalServerError(t *testing.T) {
	handler := recoverMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("test panic")
	}))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d; want 500", recorder.Code)
	}
	if got, want := recorder.Body.String(), "internal server error\n"; got != want {
		t.Fatalf("body = %q; want %q", got, want)
	}
}

func TestNewLoggerSupportsErrorLevel(t *testing.T) {
	logger := newLogger("error", "text")
	if logger.Enabled(context.Background(), slog.LevelInfo) {
		t.Fatal("error logger unexpectedly enables info")
	}
	if !logger.Enabled(context.Background(), slog.LevelError) {
		t.Fatal("error logger does not enable error")
	}
}

func TestNewLoggerFormatsAndLevels(t *testing.T) {
	for _, test := range []struct {
		level, format string
	}{
		{level: "debug", format: "json"},
		{level: "warn", format: "text"},
		{level: "info", format: "json"},
	} {
		logger := newLogger(test.level, test.format)
		if logger == nil {
			t.Fatalf("newLogger(%q, %q) returned nil", test.level, test.format)
		}
		logger.Info("test")
	}
}

func TestNewAdminMuxStatusMetricsAndPprof(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.RateLimit.Enabled = false
	b, err := backend.New("http://127.0.0.1:8081", 1)
	if err != nil {
		t.Fatal(err)
	}
	strategy, err := balancer.New(cfg.Strategy)
	if err != nil {
		t.Fatal(err)
	}
	handler := proxy.NewHandler(&cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), strategy,
		[]*backend.Backend{b}, metrics.New([]*backend.Backend{b}))
	t.Cleanup(handler.StopBackground)

	cfg.Admin.Pprof = false
	mux := newAdminMux(&cfg, handler)
	for _, path := range []string{"/status", "/metrics"} {
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusOK {
			t.Errorf("%s status = %d", path, recorder.Code)
		}
	}
	pprofRecorder := httptest.NewRecorder()
	mux.ServeHTTP(pprofRecorder, httptest.NewRequest(http.MethodGet, "/debug/pprof/", nil))
	if pprofRecorder.Code != http.StatusNotFound {
		t.Fatalf("pprof unexpectedly enabled: %d", pprofRecorder.Code)
	}

	cfg.Admin.Pprof = true
	mux = newAdminMux(&cfg, handler)
	pprofRecorder = httptest.NewRecorder()
	mux.ServeHTTP(pprofRecorder, httptest.NewRequest(http.MethodGet, "/debug/pprof/", nil))
	if pprofRecorder.Code != http.StatusOK {
		t.Fatalf("pprof status = %d", pprofRecorder.Code)
	}
}

func TestServerConstruction(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Listen = "127.0.0.1:8080"
	cfg.AdminListen = "127.0.0.1:9090"
	mux := http.NewServeMux()
	proxyServer := newProxyServer(&cfg, mux)
	adminServer := newAdminServer(&cfg, mux)
	if proxyServer.Addr != cfg.Listen || proxyServer.ReadTimeout != cfg.Proxy.RequestTimeout.Duration() ||
		proxyServer.WriteTimeout != cfg.Proxy.RequestTimeout.Duration() ||
		proxyServer.IdleTimeout != 60*time.Second {
		t.Fatalf("unexpected proxy server settings: %+v", proxyServer)
	}
	if adminServer.Addr != cfg.AdminListen || adminServer.ReadTimeout != 5*time.Second ||
		adminServer.WriteTimeout != 10*time.Second || adminServer.IdleTimeout != 20*time.Second {
		t.Fatalf("unexpected admin server settings: %+v", adminServer)
	}
}

func TestBuildBackendsAndStrategy(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Backends = []config.BackendConfig{
		{URL: "http://127.0.0.1:8081", Weight: 2},
	}
	cfg.Proxy.CircuitFailureThreshold = 3
	cfg.Proxy.CircuitCooldown = config.YAMLDuration(time.Minute)
	cfg.PassiveHealth.Enabled = true
	cfg.PassiveHealth.FailureThreshold = 4
	cfg.PassiveHealth.EjectionCooldown = config.YAMLDuration(time.Minute)

	backends, err := buildBackends(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(backends) != 1 || backends[0].GetWeight() != 2 {
		t.Fatalf("built backends = %#v", backends)
	}
	if backends[0].CircuitFailureThreshold != 3 || backends[0].CircuitCooldown != time.Minute {
		t.Fatal("startup circuit settings not applied")
	}
	strategy, err := buildStrategy(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strategy.Name() != cfg.Strategy {
		t.Fatalf("strategy name = %q", strategy.Name())
	}
	cfg.Strategy = "unknown"
	if _, err := buildStrategy(&cfg); err == nil {
		t.Fatal("unknown strategy was accepted")
	}
	if _, err := buildStrategy(nil); err == nil {
		t.Fatal("nil config strategy was accepted")
	}
	cfg.Backends[0].URL = "http://"
	if _, err := buildBackends(&cfg); err == nil {
		t.Fatal("invalid backend URL was accepted")
	}
	if _, err := buildBackends(nil); err == nil {
		t.Fatal("nil config was accepted")
	}
}

func TestMainVersionPath(t *testing.T) {
	oldArgs := os.Args
	defer func() { os.Args = oldArgs }()
	os.Args = []string{"loadbear", "--version", "--no-banner"}

	oldStdout := os.Stdout
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = write
	main()
	_ = write.Close()
	os.Stdout = oldStdout
	output, err := io.ReadAll(read)
	_ = read.Close()
	if err != nil {
		t.Fatal(err)
	}
	if len(output) == 0 {
		t.Fatal("version path wrote no output")
	}
}

func TestShutdownServerWithElapsedGrace(t *testing.T) {
	proxyServer := &http.Server{Addr: "127.0.0.1:0", Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}
	adminServer := &http.Server{Addr: "127.0.0.1:0", Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}
	cfg := config.DefaultConfig()
	handler := proxy.NewHandler(&cfg, slog.New(slog.NewTextHandler(io.Discard, nil)),
		&balancer.RoundRobin{}, nil, nil)
	t.Cleanup(handler.StopBackground)
	shutdownServer(proxyServer, adminServer, handler, time.Nanosecond)
}

func TestPrintBannerAndShutdownServer(t *testing.T) {
	oldStdout := os.Stdout
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = write
	printBanner()
	_ = write.Close()
	os.Stdout = oldStdout
	output, err := io.ReadAll(read)
	_ = read.Close()
	if err != nil {
		t.Fatal(err)
	}
	if len(output) == 0 {
		t.Fatal("printBanner wrote no output")
	}

	proxyServer := &http.Server{Addr: "127.0.0.1:0", Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}
	adminServer := &http.Server{Addr: "127.0.0.1:0", Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}
	handler := proxy.NewHandler(&config.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)),
		&balancer.RoundRobin{}, nil, nil)
	t.Cleanup(handler.StopBackground)
	shutdownServer(proxyServer, adminServer, handler, time.Millisecond)
}
