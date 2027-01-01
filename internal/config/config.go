package config

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/weaztoven/loadbear/internal/balancer"
	"gopkg.in/yaml.v3"
)

func (c *Config) Identifier() string {
	type normalizedBackend struct {
		URL    string `json:"url"`
		Weight int    `json:"weight"`
		Name   string `json:"name,omitempty"`
	}
	type normalizedConfig struct {
		Listen        string              `json:"listen"`
		AdminListen   string              `json:"admin_listen"`
		AdminPprof    bool                `json:"admin_pprof"`
		LogLevel      string              `json:"log_level"`
		LogFormat     string              `json:"log_format"`
		Strategy      string              `json:"strategy"`
		Balancing     BalancingConfig     `json:"balancing"`
		Backends      []normalizedBackend `json:"backends"`
		Routes        []RouteConfig       `json:"routes"`
		Health        HealthConfig        `json:"health"`
		PassiveHealth PassiveHealthConfig `json:"passive_health"`
		Proxy         ProxyConfig         `json:"proxy"`
		RateLimit     RateLimitConfig     `json:"rate_limit"`
		Shutdown      ShutdownConfig      `json:"shutdown"`
	}
	backends := make([]normalizedBackend, 0, len(c.Backends))
	for _, item := range c.Backends {
		backends = append(backends, normalizedBackend{URL: strings.TrimSpace(item.URL), Weight: item.Weight, Name: strings.TrimSpace(item.Name)})
	}
	sort.Slice(backends, func(i, j int) bool {
		if backends[i].URL == backends[j].URL {
			return backends[i].Weight < backends[j].Weight
		}
		return backends[i].URL < backends[j].URL
	})
	trusted := append([]string(nil), c.RateLimit.TrustedProxies...)
	sort.Strings(trusted)
	rateLimit := c.RateLimit
	rateLimit.TrustedProxies = trusted
	statuses := append([]int(nil), c.Proxy.CircuitFailureStatuses...)
	sort.Ints(statuses)
	proxy := c.Proxy
	proxy.CircuitFailureStatuses = statuses
	normalized := normalizedConfig{
		Listen: strings.TrimSpace(c.Listen), AdminListen: strings.TrimSpace(c.AdminListen),
		AdminPprof: c.Admin.Pprof, LogLevel: strings.ToLower(strings.TrimSpace(c.LogLevel)),
		LogFormat: strings.ToLower(strings.TrimSpace(c.LogFormat)),
		Strategy:  strings.ToLower(strings.TrimSpace(c.Strategy)), Backends: backends,
		Balancing: c.Balancing, Routes: append([]RouteConfig{}, c.Routes...),
		Health: c.Health, PassiveHealth: c.PassiveHealth, Proxy: proxy,
		RateLimit: rateLimit, Shutdown: c.Shutdown,
	}
	data, err := json.Marshal(normalized)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%x", sum[:])
}

const (
	DefaultListen      = ":8080"
	DefaultAdminListen = "127.0.0.1:9090"
	DefaultLogLevel    = "info"
	DefaultLogFormat   = "json"
	DefaultStrategy    = "round_robin"
	DefaultHealthPath  = "/health"
	DefaultSocketPath  = ""
)

type YAMLDuration time.Duration

func (d *YAMLDuration) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == 0 || node.Value == "" {
		return nil
	}
	if val, err := time.ParseDuration(node.Value); err == nil {
		*d = YAMLDuration(val)
		return nil
	}
	if i, err := strconv.Atoi(node.Value); err == nil {
		*d = YAMLDuration(time.Duration(i) * time.Second)
		return nil
	}
	return fmt.Errorf("invalid duration %q", node.Value)
}

func (d YAMLDuration) Duration() time.Duration {
	return time.Duration(d)
}

type BackendConfig struct {
	URL    string `yaml:"url"`
	Weight int    `yaml:"weight"`
	Name   string `yaml:"name"`
}

type RouteConfig struct {
	Name     string   `yaml:"name"`
	Host     string   `yaml:"host"`
	Path     string   `yaml:"path"`
	Backends []string `yaml:"backends"`
	Strategy string   `yaml:"strategy"`
}

type BalancingConfig struct {
	Strategy string `yaml:"strategy"`
}

type HealthConfig struct {
	Path               string       `yaml:"path"`
	Interval           YAMLDuration `yaml:"interval"`
	Timeout            YAMLDuration `yaml:"timeout"`
	HealthyThreshold   int          `yaml:"healthy_threshold"`
	UnhealthyThreshold int          `yaml:"unhealthy_threshold"`
}

type PassiveHealthConfig struct {
	Enabled          bool         `yaml:"enabled"`
	FailureThreshold int          `yaml:"failure_threshold"`
	EjectionCooldown YAMLDuration `yaml:"ejection_cooldown"`
}

type TLSConfig struct {
	Listen       string `yaml:"listen"`
	CertFile     string `yaml:"cert_file"`
	KeyFile      string `yaml:"key_file"`
	MinVersion   string `yaml:"min_version"`
	RedirectHTTP bool   `yaml:"redirect_http"`
}

type ProxyConfig struct {
	MaxIdleConns             int          `yaml:"max_idle_conns"`
	MaxIdleConnsPerHost      int          `yaml:"max_idle_conns_per_host"`
	IdleConnTimeout          YAMLDuration `yaml:"idle_conn_timeout"`
	ResponseHeaderTimeout    YAMLDuration `yaml:"response_header_timeout"`
	TLSHandshakeTimeout      YAMLDuration `yaml:"tls_handshake_timeout"`
	DialTimeout              YAMLDuration `yaml:"dial_timeout"`
	RequestTimeout           YAMLDuration `yaml:"request_timeout"`
	RequestTimeoutBudget     YAMLDuration `yaml:"request_timeout_budget"`
	RetryMaxAttempts         int          `yaml:"retry_max_attempts"`
	RetryBackoff             YAMLDuration `yaml:"retry_backoff"`
	CircuitFailureThreshold  int          `yaml:"circuit_failure_threshold"`
	CircuitCooldown          YAMLDuration `yaml:"circuit_cooldown"`
	CircuitFailureStatuses   []int        `yaml:"circuit_failure_statuses"`
	CircuitCountTunnelErrors bool         `yaml:"circuit_count_tunnel_errors"`
	TLS                      TLSConfig    `yaml:"tls"`
}

type RateLimitConfig struct {
	Enabled        bool         `yaml:"enabled"`
	Rate           float64      `yaml:"rate"`
	Burst          int          `yaml:"burst"`
	Window         YAMLDuration `yaml:"window"`
	TrustedProxies []string     `yaml:"trusted_proxies"`
}

type ShutdownConfig struct {
	GracePeriod YAMLDuration `yaml:"grace_period"`
}

type AdminConfig struct {
	Pprof bool `yaml:"pprof"`
}

type Config struct {
	Listen        string              `yaml:"listen"`
	AdminListen   string              `yaml:"admin_listen"`
	Admin         AdminConfig         `yaml:"admin"`
	LogLevel      string              `yaml:"log_level"`
	LogFormat     string              `yaml:"log_format"`
	Strategy      string              `yaml:"strategy"`
	Balancing     BalancingConfig     `yaml:"balancing"`
	Backends      []BackendConfig     `yaml:"backends"`
	Routes        []RouteConfig       `yaml:"routes"`
	Health        HealthConfig        `yaml:"health"`
	PassiveHealth PassiveHealthConfig `yaml:"passive_health"`
	Proxy         ProxyConfig         `yaml:"proxy"`
	RateLimit     RateLimitConfig     `yaml:"rate_limit"`
	Shutdown      ShutdownConfig      `yaml:"shutdown"`
}

func DefaultConfig() Config {
	return Config{
		Listen:      DefaultListen,
		AdminListen: DefaultAdminListen,
		LogLevel:    DefaultLogLevel,
		LogFormat:   DefaultLogFormat,
		Strategy:    DefaultStrategy,
		Backends:    nil,
		Health: HealthConfig{
			Path:               DefaultHealthPath,
			Interval:           YAMLDuration(10 * time.Second),
			Timeout:            YAMLDuration(2 * time.Second),
			HealthyThreshold:   2,
			UnhealthyThreshold: 2,
		},
		PassiveHealth: PassiveHealthConfig{
			Enabled:          false,
			FailureThreshold: 5,
			EjectionCooldown: YAMLDuration(30 * time.Second),
		},
		Proxy: ProxyConfig{
			MaxIdleConns:            100,
			MaxIdleConnsPerHost:     50,
			IdleConnTimeout:         YAMLDuration(90 * time.Second),
			ResponseHeaderTimeout:   YAMLDuration(10 * time.Second),
			TLSHandshakeTimeout:     YAMLDuration(10 * time.Second),
			DialTimeout:             YAMLDuration(5 * time.Second),
			RequestTimeout:          YAMLDuration(30 * time.Second),
			RequestTimeoutBudget:    YAMLDuration(0),
			RetryMaxAttempts:        2,
			RetryBackoff:            YAMLDuration(100 * time.Millisecond),
			CircuitFailureThreshold: 5,
			CircuitCooldown:         YAMLDuration(30 * time.Second),
			TLS: TLSConfig{
				MinVersion: "1.2",
			},
		},
		RateLimit: RateLimitConfig{
			Enabled: true,
			Rate:    100,
			Burst:   200,
			Window:  YAMLDuration(1 * time.Minute),
		},
		Shutdown: ShutdownConfig{GracePeriod: YAMLDuration(15 * time.Second)},
	}
}

func validateTLSFile(key, path string) error {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%s: %q: file not found (required when proxy.tls.listen is set)", key, path)
		}
		return fmt.Errorf("%s: %q: file unreadable (required when proxy.tls.listen is set): %w", key, path, err)
	}
	if info.IsDir() {
		return fmt.Errorf("%s: %q: file unreadable (required when proxy.tls.listen is set)", key, path)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0444 == 0 {
		return fmt.Errorf("%s: %q: file unreadable (required when proxy.tls.listen is set)", key, path)
	}
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("%s: %q: file unreadable (required when proxy.tls.listen is set): %w", key, path, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("%s: %q: file unreadable (required when proxy.tls.listen is set): %w", key, path, err)
	}
	return nil
}

func Load(path string) (*Config, error) {
	cfg := DefaultConfig()
	if path == "" {
		cfg.applyEnvOverrides()
		if err := cfg.Validate(); err != nil {
			return nil, err
		}
		return &cfg, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, err
	}
	cfg.applyEnvOverrides()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (c *Config) applyEnvOverrides() {
	if listen := os.Getenv("LOADBEAR_LISTEN"); listen != "" {
		c.Listen = listen
	}
	if level := os.Getenv("LOADBEAR_LOG_LEVEL"); level != "" {
		c.LogLevel = level
	}
}

func (c *Config) Validate() error {
	if strings.TrimSpace(c.Listen) == "" {
		return errors.New("listen is required")
	}
	if strings.TrimSpace(c.LogLevel) == "" {
		return errors.New("log_level is required")
	}
	if c.Strategy == "" {
		return errors.New("strategy is required")
	}
	if err := balancer.ValidateName(c.Strategy); err != nil {
		return err
	}
	if strings.TrimSpace(c.Balancing.Strategy) != "" {
		if err := balancer.ValidateName(c.Balancing.Strategy); err != nil {
			return fmt.Errorf("balancing.strategy: invalid %q: %w", c.Balancing.Strategy, err)
		}
	}
	if len(c.Backends) == 0 {
		return errors.New("backends must not be empty")
	}
	seen := map[string]struct{}{}
	seenNames := map[string]struct{}{}
	for i, backend := range c.Backends {
		field := fmt.Sprintf("backends[%d].url", i)
		if strings.TrimSpace(backend.URL) == "" {
			return fmt.Errorf("%s is required", field)
		}
		if _, ok := seen[backend.URL]; ok {
			return fmt.Errorf("%s is duplicated: %q", field, backend.URL)
		}
		seen[backend.URL] = struct{}{}
		name := strings.TrimSpace(backend.Name)
		if name != "" {
			if _, ok := seenNames[name]; ok {
				return fmt.Errorf("backends[%d].name: %q is duplicated; use a unique backend name", i, name)
			}
			seenNames[name] = struct{}{}
		}
		parsedURL, err := url.Parse(backend.URL)
		if err != nil || parsedURL.Host == "" ||
			(parsedURL.Scheme != "http" && parsedURL.Scheme != "https") {
			return fmt.Errorf("%s must be a valid HTTP(S) URL", field)
		}
		if backend.Weight <= 0 {
			return fmt.Errorf("backends[%d].weight must be positive", i)
		}
	}
	routeNames := make(map[string]struct{}, len(c.Routes))
	routePairs := make(map[string]struct{}, len(c.Routes))
	for i, route := range c.Routes {
		name := strings.TrimSpace(route.Name)
		if name == "" {
			return fmt.Errorf("routes[%d].name: %q is invalid; set a unique non-empty route name", i, route.Name)
		}
		if _, ok := routeNames[name]; ok {
			return fmt.Errorf("routes[%d].name: %q is duplicated; use a unique route name", i, name)
		}
		routeNames[name] = struct{}{}
		if len(route.Backends) == 0 {
			return fmt.Errorf("routes[%d].backends: [] is invalid; set at least one named backend", i)
		}
		for j, backendName := range route.Backends {
			backendName = strings.TrimSpace(backendName)
			if _, ok := seenNames[backendName]; !ok {
				return fmt.Errorf("routes[%d].backends[%d]: %q is unknown; reference a name declared in backends[].name", i, j, backendName)
			}
		}
		host := strings.ToLower(strings.TrimSpace(route.Host))
		if host != "" {
			if strings.Contains(host, "*") {
				if !strings.HasPrefix(host, "*.") || strings.Count(host, "*") != 1 ||
					strings.Count(host, ".") < 1 || strings.TrimPrefix(host, "*.") == "" ||
					strings.Contains(strings.TrimPrefix(host, "*."), "*") {
					return fmt.Errorf("routes[%d].host: %q is invalid; use an exact hostname or *.domain wildcard", i, route.Host)
				}
			} else if strings.ContainsAny(host, "/:*") {
				return fmt.Errorf("routes[%d].host: %q is invalid; use a hostname without port or path", i, route.Host)
			}
		}
		routePath := ""
		if strings.TrimSpace(route.Path) != "" {
			routePath = path.Clean(route.Path)
			if !strings.HasPrefix(routePath, "/") {
				return fmt.Errorf("routes[%d].path: %q is invalid; set an absolute prefix such as /api", i, route.Path)
			}
		}
		pair := host + "\x00" + routePath
		if _, ok := routePairs[pair]; ok {
			return fmt.Errorf("routes[%d]: duplicate identical (host,path) pair (%q,%q); change one route", i, host, routePath)
		}
		routePairs[pair] = struct{}{}
		if strings.TrimSpace(route.Strategy) != "" {
			if err := balancer.ValidateName(route.Strategy); err != nil {
				return fmt.Errorf("routes[%d].strategy: invalid %q: %w", i, route.Strategy, err)
			}
		}
	}
	seenFailureStatuses := make(map[int]struct{}, len(c.Proxy.CircuitFailureStatuses))
	for i, status := range c.Proxy.CircuitFailureStatuses {
		field := fmt.Sprintf("proxy.circuit_failure_statuses[%d]", i)
		if status < 100 || status > 599 {
			return fmt.Errorf("%s must be between 100 and 599", field)
		}
		if _, ok := seenFailureStatuses[status]; ok {
			return fmt.Errorf("%s is duplicated: %d", field, status)
		}
		seenFailureStatuses[status] = struct{}{}
	}
	if c.Health.Interval.Duration() <= 0 {
		return errors.New("health.interval must be positive")
	}
	if c.Health.Timeout.Duration() <= 0 {
		return errors.New("health.timeout must be positive")
	}
	if c.Health.HealthyThreshold <= 0 {
		return errors.New("health.healthy_threshold must be positive")
	}
	if c.Health.UnhealthyThreshold <= 0 {
		return errors.New("health.unhealthy_threshold must be positive")
	}
	if c.PassiveHealth.FailureThreshold <= 0 {
		return errors.New("passive_health.failure_threshold must be positive")
	}
	if c.PassiveHealth.EjectionCooldown.Duration() <= 0 {
		return errors.New("passive_health.ejection_cooldown must be positive")
	}
	if c.Proxy.IdleConnTimeout.Duration() <= 0 {
		return errors.New("proxy.idle_conn_timeout must be positive")
	}
	if c.Proxy.ResponseHeaderTimeout.Duration() <= 0 {
		return errors.New("proxy.response_header_timeout must be positive")
	}
	if c.Proxy.TLSHandshakeTimeout.Duration() <= 0 {
		return errors.New("proxy.tls_handshake_timeout must be positive")
	}
	if c.Proxy.DialTimeout.Duration() <= 0 {
		return errors.New("proxy.dial_timeout must be positive")
	}
	if c.Proxy.RequestTimeout.Duration() <= 0 {
		return errors.New("proxy.request_timeout must be positive")
	}
	if c.Proxy.RequestTimeoutBudget.Duration() < 0 {
		return errors.New("proxy.request_timeout_budget must be positive or omitted")
	}
	if c.Proxy.RetryMaxAttempts < 1 {
		return errors.New("proxy.retry_max_attempts must be at least 1")
	}
	if c.Proxy.RetryBackoff.Duration() <= 0 {
		return errors.New("proxy.retry_backoff must be positive")
	}
	if c.Proxy.CircuitCooldown.Duration() <= 0 {
		return errors.New("proxy.circuit_cooldown must be positive")
	}
	tlsListen := strings.TrimSpace(c.Proxy.TLS.Listen)
	if tlsListen != "" {
		if strings.TrimSpace(c.Proxy.TLS.CertFile) == "" {
			return fmt.Errorf("proxy.tls.cert_file: %q: file not found (required when proxy.tls.listen is set)",
				c.Proxy.TLS.CertFile)
		}
		if strings.TrimSpace(c.Proxy.TLS.KeyFile) == "" {
			return fmt.Errorf("proxy.tls.key_file: %q: file not found (required when proxy.tls.listen is set)",
				c.Proxy.TLS.KeyFile)
		}
		if _, _, err := net.SplitHostPort(tlsListen); err != nil {
			return fmt.Errorf("proxy.tls.listen=%q is invalid; set a host:port address such as 127.0.0.1:8443: %w",
				tlsListen, err)
		}
		if strings.TrimSpace(c.Listen) != "" && tlsListen == strings.TrimSpace(c.Listen) {
			return fmt.Errorf("proxy.tls.listen=%q conflicts with listen=%q; use a different HTTPS listen address",
				tlsListen, c.Listen)
		}
	}
	switch c.Proxy.TLS.MinVersion {
	case "", "1.2", "1.3":
	default:
		return fmt.Errorf("proxy.tls.min_version: invalid %q, must be \"1.2\" or \"1.3\"", c.Proxy.TLS.MinVersion)
	}
	if tlsListen != "" {
		if err := validateTLSFile("proxy.tls.cert_file", c.Proxy.TLS.CertFile); err != nil {
			return err
		}
		if err := validateTLSFile("proxy.tls.key_file", c.Proxy.TLS.KeyFile); err != nil {
			return err
		}
	}
	if c.RateLimit.Rate <= 0 {
		return errors.New("rate_limit.rate must be positive")
	}
	if c.RateLimit.Burst <= 0 {
		return errors.New("rate_limit.burst must be positive")
	}
	if c.RateLimit.Window.Duration() <= 0 {
		return errors.New("rate_limit.window must be positive")
	}
	for i, proxy := range c.RateLimit.TrustedProxies {
		proxy = strings.TrimSpace(proxy)
		if net.ParseIP(proxy) != nil {
			continue
		}
		if _, _, err := net.ParseCIDR(proxy); err != nil {
			return fmt.Errorf("rate_limit.trusted_proxies[%d] must be an IP address or CIDR", i)
		}
	}
	if c.Shutdown.GracePeriod.Duration() <= 0 {
		return errors.New("shutdown.grace_period must be positive")
	}
	return nil
}
