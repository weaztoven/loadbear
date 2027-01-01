package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/weaztoven/loadbear/internal/config"
	"github.com/weaztoven/loadbear/internal/metrics"
)

type certificateReloader struct {
	mu       sync.RWMutex
	certFile string
	keyFile  string
	metrics  *metrics.Metrics
}

func (r *certificateReloader) setFiles(certFile, keyFile string) error {
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return fmt.Errorf("load TLS certificate %q and key %q: %w", certFile, keyFile, err)
	}
	r.mu.Lock()
	r.certFile = certFile
	r.keyFile = keyFile
	r.mu.Unlock()
	_ = cert
	return nil
}

func (r *certificateReloader) getCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	r.mu.RLock()
	certFile, keyFile := r.certFile, r.keyFile
	r.mu.RUnlock()
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("load current TLS certificate %q and key %q: %w", certFile, keyFile, err)
	}
	return &cert, nil
}

type tlsObservedConn struct {
	*tls.Conn
	metrics *metrics.Metrics
	once    sync.Once
	err     error
}

func (c *tlsObservedConn) handshake() error {
	c.once.Do(func() {
		c.err = c.Conn.Handshake()
		if c.err != nil {
			if c.metrics != nil {
				c.metrics.RecordTLSHandshakeFailure()
			}
			return
		}
		if c.metrics != nil {
			c.metrics.RecordTLSHandshake(c.ConnectionState().Version)
		}
	})
	return c.err
}

func (c *tlsObservedConn) Read(p []byte) (int, error) {
	if err := c.handshake(); err != nil {
		return 0, err
	}
	return c.Conn.Read(p)
}

func (c *tlsObservedConn) Write(p []byte) (int, error) {
	if err := c.handshake(); err != nil {
		return 0, err
	}
	return c.Conn.Write(p)
}

type tlsObservedListener struct {
	net.Listener
	metrics *metrics.Metrics
}

func (l *tlsObservedListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	tlsConn, ok := conn.(*tls.Conn)
	if !ok {
		return conn, nil
	}
	return &tlsObservedConn{Conn: tlsConn, metrics: l.metrics}, nil
}

type tlsRuntime struct {
	mu             sync.RWMutex
	cfg            config.TLSConfig
	server         *http.Server
	listener       net.Listener
	done           chan struct{}
	reloader       *certificateReloader
	metrics        *metrics.Metrics
	logger         *slog.Logger
	handler        http.Handler
	requestTimeout time.Duration
}

func newTLSRuntime(cfg config.TLSConfig, handler http.Handler, collector *metrics.Metrics, logger *slog.Logger, requestTimeout ...time.Duration) *tlsRuntime {
	if logger == nil {
		logger = slog.Default()
	}
	timeout := 30 * time.Second
	if len(requestTimeout) > 0 && requestTimeout[0] > 0 {
		timeout = requestTimeout[0]
	}
	return &tlsRuntime{
		cfg: cfg, metrics: collector, logger: logger, handler: handler, requestTimeout: timeout,
		reloader: &certificateReloader{metrics: collector},
	}
}

func minTLSVersion(value string) uint16 {
	if value == "1.3" {
		return tls.VersionTLS13
	}
	return tls.VersionTLS12
}

func (r *tlsRuntime) tlsConfig() *tls.Config {
	reloader := r.reloader
	return &tls.Config{
		MinVersion:     minTLSVersion(r.cfg.MinVersion),
		NextProtos:     []string{"h2", "http/1.1"},
		GetCertificate: reloader.getCertificate,
	}
}

func (r *tlsRuntime) Start(cfg config.TLSConfig) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cfg = cfg
	if strings.TrimSpace(cfg.Listen) == "" {
		return nil
	}
	if err := r.reloader.setFiles(cfg.CertFile, cfg.KeyFile); err != nil {
		return err
	}
	raw, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen for TLS on proxy.tls.listen=%q: %w", cfg.Listen, err)
	}
	tlsConfig := r.tlsConfig()
	tlsListener := tls.NewListener(raw, tlsConfig)
	observed := &tlsObservedListener{Listener: tlsListener, metrics: r.metrics}
	server := &http.Server{
		Addr: cfg.Listen, Handler: r.handler, TLSConfig: tlsConfig,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       r.handlerTimeout(), WriteTimeout: r.handlerTimeout(),
		IdleTimeout: 60 * time.Second, MaxHeaderBytes: 1 << 20,
	}
	done := make(chan struct{})
	r.server = server
	r.listener = observed
	r.done = done
	go func() {
		defer close(done)
		if err := server.Serve(observed); err != nil && !errors.Is(err, http.ErrServerClosed) {
			r.logger.Error("TLS proxy server stopped unexpectedly", "listen", cfg.Listen, "error", err)
		}
	}()
	return nil
}

func (r *tlsRuntime) handlerTimeout() time.Duration {
	return r.requestTimeout
}

func (r *tlsRuntime) Reload(cfg config.TLSConfig) error {
	r.mu.RLock()
	old := r.cfg
	r.mu.RUnlock()
	oldListen := strings.TrimSpace(old.Listen)
	newListen := strings.TrimSpace(cfg.Listen)

	if newListen == "" {
		if oldListen == "" {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		return r.Stop(ctx)
	}
	if oldListen == newListen && old.MinVersion == cfg.MinVersion {
		if old.CertFile != cfg.CertFile || old.KeyFile != cfg.KeyFile {
			if err := r.reloader.setFiles(cfg.CertFile, cfg.KeyFile); err != nil {
				return err
			}
		}
		r.mu.Lock()
		r.cfg = cfg
		r.mu.Unlock()
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := r.Stop(ctx); err != nil {
		return err
	}
	return r.Start(cfg)
}

func (r *tlsRuntime) Stop(ctx context.Context) error {
	r.mu.Lock()
	server := r.server
	done := r.done
	r.server = nil
	r.listener = nil
	r.done = nil
	r.cfg = config.TLSConfig{MinVersion: "1.2"}
	r.mu.Unlock()
	if server == nil {
		return nil
	}
	if err := server.Shutdown(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("shutdown TLS listener: %w", err)
	}
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			_ = server.Close()
			<-done
		}
	}
	return nil
}

func (r *tlsRuntime) Server() *http.Server {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.server
}

type redirectHTTPHandler struct {
	mu        sync.RWMutex
	enabled   bool
	tlsListen string
	next      http.Handler
}

func newRedirectHTTPHandler(next http.Handler) *redirectHTTPHandler {
	return &redirectHTTPHandler{next: next}
}

func (h *redirectHTTPHandler) Configure(enabled bool, tlsListen string) {
	h.mu.Lock()
	h.enabled = enabled
	h.tlsListen = tlsListen
	h.mu.Unlock()
}

func (h *redirectHTTPHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.RLock()
	enabled, tlsListen := h.enabled, h.tlsListen
	h.mu.RUnlock()
	if !enabled {
		h.next.ServeHTTP(w, r)
		return
	}
	host := r.Host
	if parsedHost, _, err := net.SplitHostPort(r.Host); err == nil {
		host = parsedHost
	}
	_, tlsPort, err := net.SplitHostPort(tlsListen)
	if err == nil && tlsPort != "" && tlsPort != "443" {
		host = net.JoinHostPort(host, tlsPort)
	}
	location := "https://" + host + r.URL.RequestURI()
	w.Header().Set("Location", location)
	w.WriteHeader(http.StatusPermanentRedirect)
}
