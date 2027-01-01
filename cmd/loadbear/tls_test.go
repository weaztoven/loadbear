package main

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/weaztoven/loadbear/internal/config"
	"github.com/weaztoven/loadbear/internal/metrics"
)

func writeTestCertificate(t *testing.T, dir, certName, keyName, commonName string) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatal(err)
	}
	template := x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: commonName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certFile := filepath.Join(dir, certName)
	keyFile := filepath.Join(dir, keyName)
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}

func freeTLSAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	return address
}

func startTLSTestRuntime(t *testing.T, cfg config.TLSConfig) (*tlsRuntime, *http.Server) {
	t.Helper()
	collector := metrics.New(nil)
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "tls")
	})
	runtime := newTLSRuntime(cfg, handler, collector, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Second)
	if err := runtime.Start(cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = runtime.Stop(ctx)
	})
	return runtime, runtime.Server()
}

func TestTLSHTTP1AndHTTP2(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := writeTestCertificate(t, dir, "server.crt", "server.key", "localhost")
	address := freeTLSAddress(t)
	cfg := config.TLSConfig{Listen: address, CertFile: certFile, KeyFile: keyFile, MinVersion: "1.2"}
	runtime, server := startTLSTestRuntime(t, cfg)
	url := "https://" + address

	h1 := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}},
	}}
	res, err := h1.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || res.ProtoMajor != 1 {
		t.Fatalf("HTTP/1.1 response = %d %s", res.StatusCode, res.Proto)
	}
	if res.Proto != "HTTP/1.1" {
		t.Fatalf("HTTP/1.1 negotiated protocol = %q; want HTTP/1.1", res.Proto)
	}
	h1Cipher := tls.CipherSuiteName(res.TLS.CipherSuite)
	if h1Cipher == "" {
		t.Fatal("HTTP/1.1 handshake returned unknown cipher suite")
	}

	h2 := &http.Client{Transport: &http.Transport{
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13, NextProtos: []string{"h2"}},
		ForceAttemptHTTP2: true,
	}}
	res, err = h2.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || res.ProtoMajor != 2 {
		t.Fatalf("HTTP/2 response = %d %s", res.StatusCode, res.Proto)
	}
	if res.Proto != "HTTP/2.0" {
		t.Fatalf("HTTP/2 negotiated protocol = %q; want HTTP/2.0", res.Proto)
	}
	h2Cipher := tls.CipherSuiteName(res.TLS.CipherSuite)
	if h2Cipher == "" {
		t.Fatal("HTTP/2 handshake returned unknown cipher suite")
	}
	text := runtime.metrics.PrometheusText()
	h1Metric := fmt.Sprintf(`loadbear_tls_handshakes_total{version="tls1.2",cipher_suite="%s"} 1`, h1Cipher)
	h2Metric := fmt.Sprintf(`loadbear_tls_handshakes_total{version="tls1.3",cipher_suite="%s"} 1`, h2Cipher)
	if !strings.Contains(text, h1Metric) || !strings.Contains(text, h2Metric) {
		t.Fatalf("cipher-suite metrics missing: h1=%q h2=%q\n%s", h1Metric, h2Metric, text)
	}
	if server == nil {
		t.Fatal("TLS server was not created")
	}
}

func TestTLSMinVersionEnforcesTLS13(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := writeTestCertificate(t, dir, "server.crt", "server.key", "localhost")
	address := freeTLSAddress(t)
	cfg := config.TLSConfig{Listen: address, CertFile: certFile, KeyFile: keyFile, MinVersion: "1.3"}
	_, _ = startTLSTestRuntime(t, cfg)
	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12},
	}}
	if res, err := client.Get("https://" + address); err == nil {
		_ = res.Body.Close()
		t.Fatal("TLS 1.2 client was accepted with minimum TLS 1.3")
	}
}

func TestTLSRedirectHTTP308(t *testing.T) {
	plain := newRedirectHTTPHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	plain.Configure(true, "127.0.0.1:8443")
	req := httptest.NewRequest(http.MethodGet, "http://example.com/api?q=1", nil)
	req.Host = "example.com"
	recorder := httptest.NewRecorder()
	plain.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusPermanentRedirect ||
		recorder.Header().Get("Location") != "https://example.com:8443/api?q=1" {
		t.Fatalf("redirect = %d %q", recorder.Code, recorder.Header().Get("Location"))
	}
}

func TestTLSCertificateRotationAndExistingConnection(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := writeTestCertificate(t, dir, "server.crt", "server.key", "first")
	address := freeTLSAddress(t)
	cfg := config.TLSConfig{Listen: address, CertFile: certFile, KeyFile: keyFile, MinVersion: "1.2"}
	runtime, _ := startTLSTestRuntime(t, cfg)

	transport := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	client := &http.Client{Transport: transport}
	existing, err := tls.Dial("tcp", address, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	defer existing.Close()
	if _, err := io.WriteString(existing, "GET / HTTP/1.1\r\nHost: "+address+"\r\nConnection: keep-alive\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	existingResponse, err := http.ReadResponse(bufio.NewReader(existing), &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatal(err)
	}
	_ = existingResponse.Body.Close()

	writeTestCertificate(t, dir, "server-new.crt", "server-new.key", "second")
	if err := os.Remove(certFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "server-new.crt"), certFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(keyFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "server-new.key"), keyFile); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Reload(config.TLSConfig{
		Listen: address, CertFile: certFile, KeyFile: keyFile, MinVersion: "1.2",
	}); err != nil {
		t.Fatal(err)
	}

	transport.CloseIdleConnections()
	res, err := client.Get("https://" + address)
	if err != nil {
		t.Fatal(err)
	}
	presented := res.TLS.PeerCertificates[0].Subject.CommonName
	_ = res.Body.Close()
	if presented != "second" {
		t.Fatalf("rotated certificate CN = %q; want second", presented)
	}

	if _, err := io.WriteString(existing, "GET / HTTP/1.1\r\nHost: "+address+"\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	existingResponse, err = http.ReadResponse(bufio.NewReader(existing), &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatal(err)
	}
	_ = existingResponse.Body.Close()
	if existingResponse.StatusCode != http.StatusOK {
		t.Fatalf("existing connection status = %d; want 200", existingResponse.StatusCode)
	}
	transport.CloseIdleConnections()
	if runtime.Server() == nil {
		t.Fatal("TLS runtime server disappeared during certificate rotation")
	}
}

func TestTLSReloadBlockAddRemove(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := writeTestCertificate(t, dir, "server.crt", "server.key", "localhost")
	address := freeTLSAddress(t)
	collector := metrics.New(nil)
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	initialCfg := config.DefaultConfig()
	initialCfg.RateLimit.Enabled = false
	initialCfg.Proxy.TLS = config.TLSConfig{}
	runtime := newTLSRuntime(initialCfg.Proxy.TLS, handler, collector, slog.New(slog.NewTextHandler(io.Discard, nil)))
	redirect := newRedirectHTTPHandler(handler)
	redirect.Configure(false, "")

	updated := initialCfg
	updated.Backends = []config.BackendConfig{{URL: "http://127.0.0.1:8081", Weight: 1}}
	updated.Proxy.TLS = config.TLSConfig{
		Listen: address, CertFile: certFile, KeyFile: keyFile, MinVersion: "1.2", RedirectHTTP: true,
	}
	if err := runtime.Reload(updated.Proxy.TLS); err != nil {
		t.Fatal(err)
	}
	redirect.Configure(updated.Proxy.TLS.RedirectHTTP, updated.Proxy.TLS.Listen)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = runtime.Stop(ctx)
	})
	if runtime.Server() == nil {
		t.Fatal("reload did not add TLS listener")
	}
	if err := runtime.Reload(config.TLSConfig{}); err != nil {
		t.Fatal(err)
	}
	redirect.Configure(false, "")
	if runtime.Server() != nil {
		t.Fatal("reload did not remove TLS listener")
	}
}

func TestTLSReloadMissingCertificateLeavesListenerIntact(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := writeTestCertificate(t, dir, "server.crt", "server.key", "localhost")
	address := freeTLSAddress(t)
	cfg := config.TLSConfig{Listen: address, CertFile: certFile, KeyFile: keyFile, MinVersion: "1.2"}
	runtime, _ := startTLSTestRuntime(t, cfg)

	missing := config.TLSConfig{
		Listen: address, CertFile: filepath.Join(dir, "missing.crt"), KeyFile: keyFile, MinVersion: "1.2",
	}
	if err := runtime.Reload(missing); err == nil {
		t.Fatal("reload with missing certificate succeeded")
	}
	if runtime.Server() == nil {
		t.Fatal("missing-certificate reload stopped the live listener")
	}

	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}}
	res, err := client.Get("https://" + address)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("live listener status after rejected reload = %d", res.StatusCode)
	}
}

func TestTLSRuntimeReloadAddAndRemove(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := writeTestCertificate(t, dir, "server.crt", "server.key", "localhost")
	address := freeTLSAddress(t)
	collector := metrics.New(nil)
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	runtime := newTLSRuntime(config.TLSConfig{}, handler, collector, slog.New(slog.NewTextHandler(io.Discard, nil)))
	tlsCfg := config.TLSConfig{Listen: address, CertFile: certFile, KeyFile: keyFile, MinVersion: "1.2"}
	if err := runtime.Reload(tlsCfg); err != nil {
		t.Fatal(err)
	}
	if runtime.Server() == nil {
		t.Fatal("TLS listener was not added by reload")
	}
	if err := runtime.Reload(config.TLSConfig{}); err != nil {
		t.Fatal(err)
	}
	if runtime.Server() != nil {
		t.Fatal("TLS listener was not removed by reload")
	}
}

func TestTLSRuntimeShutdownDrainsInFlightRequest(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := writeTestCertificate(t, dir, "server.crt", "server.key", "localhost")
	address := freeTLSAddress(t)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	collector := metrics.New(nil)
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		started <- struct{}{}
		<-release
		w.WriteHeader(http.StatusOK)
	})
	runtime := newTLSRuntime(config.TLSConfig{Listen: address, CertFile: certFile, KeyFile: keyFile, MinVersion: "1.2"},
		handler, collector, slog.New(slog.NewTextHandler(io.Discard, nil)))
	cfg := config.TLSConfig{Listen: address, CertFile: certFile, KeyFile: keyFile, MinVersion: "1.2"}
	if err := runtime.Start(cfg); err != nil {
		t.Fatal(err)
	}

	done := make(chan *http.Response, 1)
	go func() {
		client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
		res, err := client.Get("https://" + address)
		if err == nil {
			done <- res
		}
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("TLS request did not start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	shutdownDone := make(chan error, 1)
	go func() {
		shutdownDone <- runtime.Stop(ctx)
	}()
	close(release)
	select {
	case res := <-done:
		_ = res.Body.Close()
	case <-time.After(time.Second):
		t.Fatal("TLS request did not drain")
	}
	select {
	case err := <-shutdownDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("TLS shutdown did not finish")
	}
}

func TestRedirectHandlerPlaintextFallback(t *testing.T) {
	plain := newRedirectHTTPHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	plain.Configure(false, "")
	res := httptest.NewRecorder()
	plain.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "http://example.com/", nil))
	if res.Code != http.StatusNoContent {
		t.Fatalf("plaintext fallback status = %d", res.Code)
	}
	if strings.Contains(res.Header().Get("Location"), "https://") {
		t.Fatal("plaintext fallback unexpectedly redirected")
	}
}
