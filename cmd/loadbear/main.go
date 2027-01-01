package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/weaztoven/loadbear/internal/backend"
	"github.com/weaztoven/loadbear/internal/balancer"
	"github.com/weaztoven/loadbear/internal/config"
	"github.com/weaztoven/loadbear/internal/health"
	"github.com/weaztoven/loadbear/internal/metrics"
	"github.com/weaztoven/loadbear/internal/proxy"
	"github.com/weaztoven/loadbear/internal/version"
)

func main() {
	var configPath string
	var noBanner bool
	var showVersion bool
	flagSet := flag.NewFlagSet("loadbear", flag.ContinueOnError)
	flagSet.StringVar(&configPath, "config", "", "path to YAML config file")
	flagSet.BoolVar(&noBanner, "no-banner", false, "disable startup banner")
	flagSet.BoolVar(&showVersion, "version", false, "print version information and exit")
	if err := flagSet.Parse(os.Args[1:]); err != nil {
		os.Exit(1)
	}
	if showVersion {
		fmt.Println(version.String())
		return
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "config error: %v\n", err)
		os.Exit(1)
	}
	logger := newLogger(cfg.LogLevel, cfg.LogFormat)
	if !noBanner {
		printBanner()
	}
	registry, backends, err := buildBackendRegistry(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid backend: %v\n", err)
		os.Exit(1)
	}
	routes, err := proxy.NewRouteTable(cfg, registry)
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid routes: %v\n", err)
		os.Exit(1)
	}
	strategy, err := buildStrategy(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "strategy error: %v\n", err)
		os.Exit(1)
	}
	metricsCollector := metrics.New(backends)
	handler := proxy.NewHandler(cfg, logger, strategy, backends, metricsCollector)
	handler.SetRoutes(routes)
	defer handler.StopBackground()
	adminMux := newAdminMux(cfg, handler)
	proxyMux := http.NewServeMux()
	proxyMux.Handle("/", recoverMiddleware(handler))
	redirectHandler := newRedirectHTTPHandler(proxyMux)
	redirectHandler.Configure(cfg.Proxy.TLS.Listen != "" && cfg.Proxy.TLS.RedirectHTTP, cfg.Proxy.TLS.Listen)
	proxyServer := newProxyServer(cfg, redirectHandler)
	adminServer := newAdminServer(cfg, adminMux)
	tlsRuntime := newTLSRuntime(cfg.Proxy.TLS, proxyMux, metricsCollector, logger, cfg.Proxy.RequestTimeout.Duration())
	if cfg.Proxy.TLS.Listen != "" {
		if err := tlsRuntime.Start(cfg.Proxy.TLS); err != nil {
			logger.Error("failed to start TLS listener", "listen", cfg.Proxy.TLS.Listen, "error", err)
			os.Exit(1)
		}
	}
	if cfg.Health.Path == "" {
		cfg.Health.Path = "/health"
	}
	healthChecker := health.New(backends, cfg.Health.Path, cfg.Health.Interval.Duration(), cfg.Health.Timeout.Duration(), cfg.Health.HealthyThreshold, cfg.Health.UnhealthyThreshold, logger)
	healthChecker.Start()
	shutdownCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	reloadSignals, stopReloadSignal := registerReloadSignal()
	defer stopReloadSignal()
	reloader := newReloadManager(configPath, cfg, handler, healthChecker, logger)
	reloader.tlsRuntime = tlsRuntime
	reloader.redirectHandler = redirectHandler
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if err := proxyServer.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			logger.Error("proxy server stopped unexpectedly", "error", err)
		}
	}()
	go func() {
		defer wg.Done()
		if err := adminServer.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			logger.Error("admin server stopped unexpectedly", "error", err)
		}
	}()
	logger.Info("loadbear started", "listen", cfg.Listen, "admin_listen", cfg.AdminListen, "strategy", cfg.Strategy)
	for {
		select {
		case <-shutdownCtx.Done():
			logger.Info("shutdown initiated")
			shutdownServers := []*http.Server{}
			if tlsRuntime.Server() != nil {
				shutdownServers = append(shutdownServers, tlsRuntime.Server())
			}
			shutdownServer(proxyServer, adminServer, handler, cfg.Shutdown.GracePeriod.Duration(), shutdownServers...)
			logger.Info("goodbye")
			reloader.StopHealthChecker()
			handler.StopBackground()
			wg.Wait()
			return
		case <-reloadSignals:
			drainReloadSignals(reloadSignals)
			_ = reloader.ReloadFromFile()
		}
	}
}

func buildBackends(cfg *config.Config) ([]*backend.Backend, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config is nil")
	}
	backends := make([]*backend.Backend, 0, len(cfg.Backends))
	for _, item := range cfg.Backends {
		parsed, err := backend.New(item.URL, item.Weight)
		if err != nil {
			return nil, fmt.Errorf("invalid backend %q: %w", item.URL, err)
		}
		parsed.CircuitFailureThreshold = cfg.Proxy.CircuitFailureThreshold
		parsed.CircuitCooldown = cfg.Proxy.CircuitCooldown.Duration()
		parsed.ConfigurePassiveHealth(cfg.PassiveHealth.Enabled,
			cfg.PassiveHealth.FailureThreshold,
			cfg.PassiveHealth.EjectionCooldown.Duration())
		backends = append(backends, parsed)
	}
	return backends, nil
}

func buildBackendRegistry(cfg *config.Config) (map[string]*backend.Backend, []*backend.Backend, error) {
	backends, err := buildBackends(cfg)
	if err != nil {
		return nil, nil, err
	}
	registry := make(map[string]*backend.Backend)
	for i, item := range cfg.Backends {
		name := strings.TrimSpace(item.Name)
		if name != "" {
			registry[name] = backends[i]
		}
	}
	return registry, backends, nil
}

func newProxyServer(cfg *config.Config, handler http.Handler) *http.Server {
	return &http.Server{
		Addr: cfg.Listen, Handler: handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       cfg.Proxy.RequestTimeout.Duration(),
		WriteTimeout:      cfg.Proxy.RequestTimeout.Duration(),
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
}

func newAdminServer(cfg *config.Config, handler http.Handler) *http.Server {
	return &http.Server{
		Addr: cfg.AdminListen, Handler: handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       20 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
}

func buildStrategy(cfg *config.Config) (balancer.Strategy, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config is nil")
	}
	strategy, err := balancer.New(cfg.Strategy)
	if err != nil {
		return nil, fmt.Errorf("strategy error: %w", err)
	}
	return strategy, nil
}

func newAdminMux(cfg *config.Config, handler *proxy.Handler) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/status", handler.StatusEndpoint)
	mux.HandleFunc("/metrics", handler.MetricsEndpoint)
	if cfg.Admin.Pprof {
		mux.HandleFunc("/debug/pprof/", pprof.Index)
		mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
		mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
		mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
		mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
		for _, name := range []string{"allocs", "block", "goroutine", "heap", "mutex", "threadcreate"} {
			mux.Handle("/debug/pprof/"+name, pprof.Handler(name))
		}
	}
	return mux
}

func drainReloadSignals(signals <-chan os.Signal) {
	for signals != nil {
		select {
		case <-signals:
		default:
			return
		}
	}
}

func shutdownServer(proxyServer *http.Server, adminServer *http.Server, handler *proxy.Handler, grace time.Duration, tlsServers ...*http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	if handler != nil {
		handler.BeginShutdown()
	}
	_ = proxyServer.Shutdown(ctx)
	_ = adminServer.Shutdown(ctx)
	for _, tlsServer := range tlsServers {
		if tlsServer != nil {
			_ = tlsServer.Shutdown(ctx)
		}
	}
	if ctx.Err() != nil {
		_ = proxyServer.Close()
		_ = adminServer.Close()
		for _, tlsServer := range tlsServers {
			if tlsServer != nil {
				_ = tlsServer.Close()
			}
		}
	}
	if handler != nil {
		handler.Shutdown(ctx)
	}
}

func recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				buf := make([]byte, 1024)
				n := 0
				for i := 0; i < 10; i++ {
					if n >= len(buf) {
						break
					}
					buf[n] = 0
					n++
				}
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("internal server error\n"))
				fmt.Printf("panic recovered: %v\n", rec)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func newLogger(level, format string) *slog.Logger {
	opts := &slog.HandlerOptions{Level: slog.LevelInfo}
	if strings.ToLower(level) == "debug" {
		opts.Level = slog.LevelDebug
	}
	if strings.ToLower(level) == "warn" {
		opts.Level = slog.LevelWarn
	}
	if strings.ToLower(level) == "error" {
		opts.Level = slog.LevelError
	}
	if strings.ToLower(format) == "json" {
		return slog.New(slog.NewJSONHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewTextHandler(os.Stdout, opts))
}

func printBanner() {
	fmt.Println("   .-========-. ")
	fmt.Println("  /  .-.  .-. \\")
	fmt.Println("  |  /   \\ /   |")
	fmt.Println("  |  \\_// \\_// |")
	fmt.Println("  |   ___   ___|")
	fmt.Println("   `-.___.__.-'  loadbear")
}
