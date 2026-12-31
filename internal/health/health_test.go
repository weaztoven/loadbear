package health

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weaztoven/loadbear/internal/backend"
)

func TestHealthThresholdTransitions(t *testing.T) {
	var status atomic.Int32
	status.Store(http.StatusOK)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(int(status.Load()))
		_, _ = fmt.Fprintln(w, "health")
	}))
	defer server.Close()
	b, err := backend.New(server.URL, 1)
	if err != nil {
		t.Fatal(err)
	}
	checker := New([]*backend.Backend{b}, "/health", time.Hour, time.Second, 2, 2,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer checker.Stop()

	if !checker.check(b) || !b.IsHealthy() {
		t.Fatal("healthy backend was not kept healthy")
	}
	status.Store(http.StatusServiceUnavailable)
	checker.check(b)
	if !b.IsHealthy() {
		t.Fatal("backend went unhealthy before reaching unhealthy threshold")
	}
	checker.check(b)
	if b.IsHealthy() {
		t.Fatal("backend remained healthy after unhealthy threshold")
	}
	status.Store(http.StatusOK)
	checker.check(b)
	if b.IsHealthy() {
		t.Fatal("backend recovered before reaching healthy threshold")
	}
	checker.check(b)
	if !b.IsHealthy() {
		t.Fatal("backend did not recover after healthy threshold")
	}
	if checker.check(nil) {
		t.Fatal("nil backend check returned healthy")
	}
}

func TestHealthCheckErrorAndPathHandling(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ready" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	b, err := backend.New(server.URL+"/", 1)
	if err != nil {
		t.Fatal(err)
	}
	checker := New([]*backend.Backend{b}, "/ready", time.Hour, time.Second, 1, 1,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if !checker.check(b) {
		t.Fatal("expected health check to normalize slash and use configured path")
	}
	server.Close()
	if checker.check(b) {
		t.Fatal("closed backend returned healthy")
	}
	if b.IsHealthy() {
		t.Fatal("closed backend was not marked unhealthy")
	}
	checker.Stop()
}

func TestCheckerStopsCleanly(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	b, err := backend.New(server.URL, 1)
	if err != nil {
		t.Fatal(err)
	}
	checker := New([]*backend.Backend{b}, "/health", time.Millisecond, time.Second, 1, 1,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	checker.Start()
	checker.Stop()
	select {
	case <-checker.done:
	default:
		t.Fatal("checker goroutine did not stop")
	}
	checker.Stop()
}

func TestSetBackendsRemovesRemovedState(t *testing.T) {
	first, err := backend.New("http://127.0.0.1:8081", 1)
	if err != nil {
		t.Fatal(err)
	}
	second, err := backend.New("http://127.0.0.1:8082", 1)
	if err != nil {
		t.Fatal(err)
	}
	checker := New([]*backend.Backend{first, second}, "/health", time.Hour, time.Second, 1, 1,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	checker.check(first)
	checker.SetBackends([]*backend.Backend{second})
	snapshot := checker.backendSnapshot()
	if len(snapshot) != 1 || snapshot[0] != second {
		t.Fatalf("backend snapshot = %#v; want only second", snapshot)
	}
	checker.Stop()
}

func TestCanceledCheckDoesNotMarkBackendUnhealthy(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()
	b, err := backend.New(server.URL, 1)
	if err != nil {
		t.Fatal(err)
	}
	checker := New([]*backend.Backend{b}, "/health", time.Hour, time.Millisecond, 1, 1,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	checker.cancel()
	if checker.check(b) {
		t.Fatal("canceled checker returned healthy")
	}
	if !b.IsHealthy() {
		t.Fatal("canceled check changed backend health")
	}
	checker.Stop()
}

func TestCheckerStopBeforeStart(t *testing.T) {
	checker := New(nil, "/health", 0, time.Second, 1, 1, slog.Default())
	checker.Stop()
	select {
	case <-checker.done:
	default:
		t.Fatal("stop before start did not finish")
	}
	checker.Start()
}
