package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

var readmeFieldPattern = regexp.MustCompile("(?m)^\\| `([^`]+)` \\|")

func configurableFields(t reflect.Type, prefix string) map[string]bool {
	fields := make(map[string]bool)
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		tag := strings.Split(field.Tag.Get("yaml"), ",")[0]
		if tag == "" || tag == "-" {
			continue
		}
		name := tag
		if prefix != "" {
			name = prefix + "." + tag
		}
		kind := field.Type
		if kind.Kind() == reflect.Pointer {
			kind = kind.Elem()
		}
		if kind.Kind() == reflect.Slice {
			element := kind.Elem()
			if element.Kind() == reflect.Struct && element.PkgPath() != "" {
				for fieldName := range configurableFields(element, name+"[]") {
					fields[fieldName] = true
				}
			} else {
				fields[name] = true
			}
		} else if kind.Kind() == reflect.Struct && kind.PkgPath() != "" &&
			kind != reflect.TypeOf(YAMLDuration(0)) {
			for fieldName := range configurableFields(kind, name) {
				fields[fieldName] = true
			}
		} else {
			fields[name] = true
		}
	}
	return fields
}

func readmeConfigFields(t *testing.T) map[string]bool {
	t.Helper()
	data, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	fields := make(map[string]bool)
	inTable := false
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "## Configuration reference") {
			inTable = true
			continue
		}
		if inTable && strings.HasPrefix(line, "## ") {
			break
		}
		match := readmeFieldPattern.FindStringSubmatch(line)
		if match != nil {
			fields[match[1]] = true
		}
	}
	return fields
}

func TestREADMEConfigurationFieldsMatchConfigStructs(t *testing.T) {
	structFields := configurableFields(reflect.TypeOf(Config{}), "")
	readmeFields := readmeConfigFields(t)

	for field := range structFields {
		if !readmeFields[field] {
			t.Errorf("config field %q exists in structs but is missing from README configuration table", field)
		}
	}
	for field := range readmeFields {
		if field == "backends" || field == "routes" {
			continue
		}
		if !structFields[field] {
			t.Errorf("README configuration table field %q does not exist in config structs", field)
		}
	}
}

func validConfig() Config {
	cfg := DefaultConfig()
	cfg.Backends = []BackendConfig{{URL: "http://127.0.0.1:8081", Weight: 1}}
	return cfg
}

func TestConfigValidation(t *testing.T) {
	tests := []struct {
		name      string
		change    func(*Config)
		wantField string
	}{
		{name: "listen", change: func(c *Config) { c.Listen = " " }, wantField: "listen"},
		{name: "log level", change: func(c *Config) { c.LogLevel = "" }, wantField: "log_level"},
		{name: "empty strategy", change: func(c *Config) { c.Strategy = "" }, wantField: "strategy"},
		{name: "unknown strategy", change: func(c *Config) { c.Strategy = "least_used" }, wantField: "strategy"},
		{name: "no backends", change: func(c *Config) { c.Backends = nil }, wantField: "backends"},
		{name: "empty backend URL", change: func(c *Config) { c.Backends[0].URL = " " }, wantField: "backends[0].url"},
		{name: "malformed backend URL", change: func(c *Config) { c.Backends[0].URL = "http://" }, wantField: "backends[0].url"},
		{name: "duplicate backend", change: func(c *Config) { c.Backends = append(c.Backends, c.Backends[0]) }, wantField: "backends[1].url"},
		{name: "zero weight", change: func(c *Config) { c.Backends[0].Weight = 0 }, wantField: "backends[0].weight"},
		{name: "negative weight", change: func(c *Config) { c.Backends[0].Weight = -1 }, wantField: "backends[0].weight"},
		{name: "health interval", change: func(c *Config) { c.Health.Interval = YAMLDuration(0) }, wantField: "health.interval"},
		{name: "health timeout", change: func(c *Config) { c.Health.Timeout = YAMLDuration(0) }, wantField: "health.timeout"},
		{name: "healthy threshold", change: func(c *Config) { c.Health.HealthyThreshold = 0 }, wantField: "health.healthy_threshold"},
		{name: "unhealthy threshold", change: func(c *Config) { c.Health.UnhealthyThreshold = 0 }, wantField: "health.unhealthy_threshold"},
		{name: "passive failure threshold", change: func(c *Config) { c.PassiveHealth.FailureThreshold = 0 }, wantField: "passive_health.failure_threshold"},
		{name: "passive ejection cooldown", change: func(c *Config) { c.PassiveHealth.EjectionCooldown = YAMLDuration(0) }, wantField: "passive_health.ejection_cooldown"},
		{name: "idle connection timeout", change: func(c *Config) { c.Proxy.IdleConnTimeout = YAMLDuration(0) }, wantField: "proxy.idle_conn_timeout"},
		{name: "response header timeout", change: func(c *Config) { c.Proxy.ResponseHeaderTimeout = YAMLDuration(0) }, wantField: "proxy.response_header_timeout"},
		{name: "TLS handshake timeout", change: func(c *Config) { c.Proxy.TLSHandshakeTimeout = YAMLDuration(0) }, wantField: "proxy.tls_handshake_timeout"},
		{name: "dial timeout", change: func(c *Config) { c.Proxy.DialTimeout = YAMLDuration(0) }, wantField: "proxy.dial_timeout"},
		{name: "request timeout", change: func(c *Config) { c.Proxy.RequestTimeout = YAMLDuration(0) }, wantField: "proxy.request_timeout"},
		{name: "negative request timeout budget", change: func(c *Config) { c.Proxy.RequestTimeoutBudget = YAMLDuration(-time.Second) }, wantField: "proxy.request_timeout_budget"},
		{name: "retry attempts", change: func(c *Config) { c.Proxy.RetryMaxAttempts = 0 }, wantField: "proxy.retry_max_attempts"},
		{name: "retry backoff", change: func(c *Config) { c.Proxy.RetryBackoff = YAMLDuration(0) }, wantField: "proxy.retry_backoff"},
		{name: "circuit cooldown", change: func(c *Config) { c.Proxy.CircuitCooldown = YAMLDuration(0) }, wantField: "proxy.circuit_cooldown"},
		{name: "rate", change: func(c *Config) { c.RateLimit.Rate = 0 }, wantField: "rate_limit.rate"},
		{name: "burst", change: func(c *Config) { c.RateLimit.Burst = 0 }, wantField: "rate_limit.burst"},
		{name: "rate window", change: func(c *Config) { c.RateLimit.Window = YAMLDuration(0) }, wantField: "rate_limit.window"},
		{name: "invalid trusted proxy", change: func(c *Config) { c.RateLimit.TrustedProxies = []string{"not-an-ip"} }, wantField: "rate_limit.trusted_proxies[0]"},
		{name: "shutdown grace", change: func(c *Config) { c.Shutdown.GracePeriod = YAMLDuration(0) }, wantField: "shutdown.grace_period"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := validConfig()
			test.change(&cfg)
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), test.wantField) {
				t.Fatalf("Validate() error = %v; want field %q", err, test.wantField)
			}
		})
	}
	valid := validConfig()
	valid.RateLimit.TrustedProxies = []string{"127.0.0.1", "192.0.2.0/24", "2001:db8::/32"}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	valid.Strategy = "weighted_round_robin"
	if err := valid.Validate(); err != nil {
		t.Fatalf("weighted_round_robin alias rejected: %v", err)
	}
}

func TestRouteValidation(t *testing.T) {
	tests := []struct {
		name      string
		change    func(*Config)
		wantField string
	}{
		{
			name: "duplicate route name",
			change: func(c *Config) {
				c.Backends[0].Name = "api"
				c.Routes = []RouteConfig{{Name: "route", Backends: []string{"api"}}, {Name: "route", Backends: []string{"api"}}}
			},
			wantField: "routes[1].name",
		},
		{
			name: "unknown backend",
			change: func(c *Config) {
				c.Backends[0].Name = "api"
				c.Routes = []RouteConfig{{Name: "route", Backends: []string{"missing"}}}
			},
			wantField: "routes[0].backends[0]",
		},
		{
			name: "empty backends",
			change: func(c *Config) {
				c.Routes = []RouteConfig{{Name: "route"}}
			},
			wantField: "routes[0].backends",
		},
		{
			name: "wildcard syntax",
			change: func(c *Config) {
				c.Backends[0].Name = "api"
				c.Routes = []RouteConfig{{Name: "route", Host: "api.*.example", Backends: []string{"api"}}}
			},
			wantField: "routes[0].host",
		},
		{
			name: "duplicate host path",
			change: func(c *Config) {
				c.Backends[0].Name = "api"
				c.Routes = []RouteConfig{
					{Name: "one", Host: "api.example", Path: "/v1", Backends: []string{"api"}},
					{Name: "two", Host: "api.example", Path: "/v1", Backends: []string{"api"}},
				}
			},
			wantField: "routes[1]",
		},
		{
			name: "invalid route strategy",
			change: func(c *Config) {
				c.Backends[0].Name = "api"
				c.Routes = []RouteConfig{{Name: "route", Backends: []string{"api"}, Strategy: "least_used"}}
			},
			wantField: "routes[0].strategy",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := validConfig()
			err := func() error {
				test.change(&cfg)
				return cfg.Validate()
			}()
			if err == nil || !strings.Contains(err.Error(), test.wantField) {
				t.Fatalf("Validate() error = %v; want field %q", err, test.wantField)
			}
		})
	}

	cfg := validConfig()
	cfg.Backends[0].Name = "api"
	cfg.Balancing.Strategy = "weighted_round_robin"
	cfg.Routes = []RouteConfig{
		{Name: "catchall", Backends: []string{"api"}},
		{Name: "api", Host: "api.example", Path: "/v1", Backends: []string{"api"}, Strategy: "least_connections"},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid route config rejected: %v", err)
	}
}

func TestCircuitFailureStatusesValidation(t *testing.T) {
	for _, test := range []struct {
		name     string
		statuses string
	}{
		{name: "below minimum", statuses: "99"},
		{name: "above maximum", statuses: "600"},
		{name: "duplicate", statuses: "429, 429"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			data := []byte("backends:\n  - url: http://127.0.0.1:8081\n    weight: 1\nproxy:\n  circuit_failure_statuses: [" + test.statuses + "]\n")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(path)
			if err == nil || !strings.Contains(err.Error(), "proxy.circuit_failure_statuses") {
				t.Fatalf("Load error = %v; want proxy.circuit_failure_statuses validation error", err)
			}
		})
	}
}

func TestTunnelErrorCircuitConfigDefaultsAndNoWindow(t *testing.T) {
	defaults := DefaultConfig()
	if defaults.Proxy.CircuitCountTunnelErrors {
		t.Fatal("tunnel-error circuit counting should be disabled by default")
	}
	cfg := validConfig()
	if err := yaml.Unmarshal([]byte("proxy:\n  circuit_count_tunnel_errors: true\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	if !cfg.Proxy.CircuitCountTunnelErrors {
		t.Fatal("proxy.circuit_count_tunnel_errors was not loaded")
	}
}

func TestAdminPprofMustBeBoolean(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	data := []byte("backends:\n  - url: http://127.0.0.1:8081\n    weight: 1\nadmin:\n  pprof: enabled\n")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("non-boolean admin.pprof value was accepted")
	}
}

func TestConfigIdentifierNormalizesOrdering(t *testing.T) {
	cfg := validConfig()
	cfg.Backends = []BackendConfig{
		{URL: "http://127.0.0.1:8082", Weight: 1},
		{URL: "http://127.0.0.1:8081", Weight: 2},
	}
	cfg.RateLimit.TrustedProxies = []string{"192.0.2.0/24", "127.0.0.1"}
	cfg.Proxy.CircuitFailureStatuses = []int{429, 503}
	first := cfg.Identifier()
	cfg.Backends[0], cfg.Backends[1] = cfg.Backends[1], cfg.Backends[0]
	cfg.RateLimit.TrustedProxies[0], cfg.RateLimit.TrustedProxies[1] = cfg.RateLimit.TrustedProxies[1], cfg.RateLimit.TrustedProxies[0]
	cfg.Proxy.CircuitFailureStatuses[0], cfg.Proxy.CircuitFailureStatuses[1] = cfg.Proxy.CircuitFailureStatuses[1], cfg.Proxy.CircuitFailureStatuses[0]
	second := cfg.Identifier()
	if first != second {
		t.Fatalf("normalized config identifiers differ: %q != %q", first, second)
	}
	if len(first) != 64 {
		t.Fatalf("config identifier length = %d; want 64", len(first))
	}
}

func TestLoadDefaultsAndEnvironmentOverrides(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	data := []byte("backends:\n  - url: http://127.0.0.1:8081\n    weight: 1\nrate_limit:\n  trusted_proxies: [127.0.0.1, 192.0.2.0/24]\n")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOADBEAR_LISTEN", ":8181")
	t.Setenv("LOADBEAR_LOG_LEVEL", "debug")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != ":8181" || cfg.LogLevel != "debug" {
		t.Fatalf("environment overrides not applied: listen=%q log=%q", cfg.Listen, cfg.LogLevel)
	}
	if len(cfg.RateLimit.TrustedProxies) != 2 || cfg.RateLimit.TrustedProxies[1] != "192.0.2.0/24" {
		t.Fatalf("trusted proxy list not parsed: %#v", cfg.RateLimit.TrustedProxies)
	}
	defaults := DefaultConfig()
	if cfg.AdminListen != defaults.AdminListen || cfg.LogFormat != defaults.LogFormat ||
		cfg.Strategy != defaults.Strategy || cfg.Health.Path != defaults.Health.Path ||
		cfg.Proxy.RequestTimeoutBudget.Duration() != 0 ||
		cfg.PassiveHealth.Enabled != false ||
		cfg.PassiveHealth.FailureThreshold != 5 ||
		cfg.PassiveHealth.EjectionCooldown.Duration() != 30*time.Second ||
		cfg.Proxy.MaxIdleConns != defaults.Proxy.MaxIdleConns ||
		cfg.Proxy.RetryMaxAttempts != defaults.Proxy.RetryMaxAttempts ||
		cfg.RateLimit.Burst != defaults.RateLimit.Burst ||
		cfg.Shutdown.GracePeriod.Duration() != defaults.Shutdown.GracePeriod.Duration() {
		t.Fatalf("optional YAML fields did not keep defaults: %+v", cfg)
	}
	if defaults.AdminListen != "127.0.0.1:9090" {
		t.Fatalf("admin listen default = %q", defaults.AdminListen)
	}
	if defaults.Admin.Pprof {
		t.Fatal("admin pprof should be disabled by default")
	}
}

func TestLoadErrors(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Fatal("missing config file succeeded")
	}
	path := filepath.Join(t.TempDir(), "bad-duration.yaml")
	if err := os.WriteFile(path, []byte("backends:\n  - url: http://127.0.0.1:8081\n    weight: 1\nhealth:\n  interval: soon\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "duration") {
		t.Fatalf("bad duration error = %v", err)
	}
}

func TestYAMLDurationParsing(t *testing.T) {
	for _, test := range []struct {
		input string
		want  time.Duration
		err   bool
	}{
		{input: "15s", want: 15 * time.Second},
		{input: "2", want: 2 * time.Second},
		{input: `""`, want: 0},
		{input: "soon", err: true},
	} {
		var decoded struct {
			Value YAMLDuration `yaml:"value"`
		}
		err := yaml.Unmarshal([]byte("value: "+test.input+"\n"), &decoded)
		if (err != nil) != test.err {
			t.Fatalf("yaml.Unmarshal(%q) error = %v; wantErr %v", test.input, err, test.err)
		}
		if err == nil && decoded.Value.Duration() != test.want {
			t.Fatalf("yaml.Unmarshal(%q) = %s; want %s", test.input, decoded.Value.Duration(), test.want)
		}
	}
	if got := YAMLDuration(3 * time.Second).Duration(); got != 3*time.Second {
		t.Fatalf("Duration() = %s", got)
	}
}

func TestTLSConfigValidation(t *testing.T) {
	tests := []struct {
		name      string
		change    func(*Config)
		wantField string
	}{
		{
			name: "missing cert",
			change: func(c *Config) {
				c.Proxy.TLS.Listen = "127.0.0.1:8443"
				c.Proxy.TLS.KeyFile = "server.key"
			},
			wantField: "proxy.tls.cert_file",
		},
		{
			name: "missing key",
			change: func(c *Config) {
				c.Proxy.TLS.Listen = "127.0.0.1:8443"
				c.Proxy.TLS.CertFile = "server.crt"
			},
			wantField: "proxy.tls.key_file",
		},
		{
			name: "invalid listen",
			change: func(c *Config) {
				c.Proxy.TLS.Listen = "8443"
				c.Proxy.TLS.CertFile = "server.crt"
				c.Proxy.TLS.KeyFile = "server.key"
			},
			wantField: "proxy.tls.listen",
		},
		{
			name: "invalid min version",
			change: func(c *Config) {
				c.Proxy.TLS.MinVersion = "1.1"
			},
			wantField: "proxy.tls.min_version",
		},
		{
			name: "listen conflict",
			change: func(c *Config) {
				c.Proxy.TLS.Listen = c.Listen
				c.Proxy.TLS.CertFile = "server.crt"
				c.Proxy.TLS.KeyFile = "server.key"
			},
			wantField: "proxy.tls.listen",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := validConfig()
			test.change(&cfg)
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), test.wantField) {
				t.Fatalf("Validate() error = %v; want field %q", err, test.wantField)
			}
		})
	}
	cfg := validConfig()
	dir := t.TempDir()
	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")
	if err := os.WriteFile(certFile, []byte("cert"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, []byte("key"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg.Proxy.TLS.Listen = "127.0.0.1:8443"
	cfg.Proxy.TLS.CertFile = certFile
	cfg.Proxy.TLS.KeyFile = keyFile
	cfg.Proxy.TLS.MinVersion = "1.3"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid TLS config rejected: %v", err)
	}
}

func TestTLSFileValidationErrors(t *testing.T) {
	dir := t.TempDir()
	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")
	if err := os.WriteFile(certFile, []byte("cert"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, []byte("key"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name      string
		certFile  string
		keyFile   string
		wantError string
	}{
		{name: "missing cert", certFile: filepath.Join(dir, "missing.crt"), keyFile: keyFile,
			wantError: fmt.Sprintf("proxy.tls.cert_file: %q: file not found (required when proxy.tls.listen is set)", filepath.Join(dir, "missing.crt"))},
		{name: "missing key", certFile: certFile, keyFile: filepath.Join(dir, "missing.key"),
			wantError: fmt.Sprintf("proxy.tls.key_file: %q: file not found (required when proxy.tls.listen is set)", filepath.Join(dir, "missing.key"))},
		{name: "unreadable cert", certFile: dir, keyFile: keyFile,
			wantError: fmt.Sprintf("proxy.tls.cert_file: %q: file unreadable (required when proxy.tls.listen is set)", dir)},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := validConfig()
			cfg.Proxy.TLS.Listen = "127.0.0.1:8443"
			cfg.Proxy.TLS.CertFile = test.certFile
			cfg.Proxy.TLS.KeyFile = test.keyFile
			if err := cfg.Validate(); err == nil ||
				!strings.Contains(err.Error(), test.wantError) ||
				!strings.Contains(err.Error(), "(required when proxy.tls.listen is set)") {
				t.Fatalf("Validate() error = %v; want %q", err, test.wantError)
			}
		})
	}
}

func TestTLSMinVersionErrorText(t *testing.T) {
	cfg := validConfig()
	cfg.Proxy.TLS.MinVersion = "1.1"
	err := cfg.Validate()
	if err == nil || err.Error() != `proxy.tls.min_version: invalid "1.1", must be "1.2" or "1.3"` {
		t.Fatalf("min version error = %v", err)
	}
}

func TestLoadTLSConfigAndDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tls.yaml")
	dir := t.TempDir()
	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")
	if err := os.WriteFile(certFile, []byte("cert"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, []byte("key"), 0600); err != nil {
		t.Fatal(err)
	}
	data := []byte("backends:\n  - url: http://127.0.0.1:8081\n    weight: 1\nproxy:\n  tls:\n    listen: \"127.0.0.1:8443\"\n    cert_file: " + fmt.Sprintf("%q", certFile) + "\n    key_file: " + fmt.Sprintf("%q", keyFile) + "\n    redirect_http: true\n")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Proxy.TLS.MinVersion != "1.2" ||
		!cfg.Proxy.TLS.RedirectHTTP ||
		cfg.Proxy.TLS.Listen != "127.0.0.1:8443" {
		t.Fatalf("TLS config not loaded: %+v", cfg.Proxy.TLS)
	}
}

func TestExampleConfigsLoad(t *testing.T) {
	for _, file := range []string{
		"../../examples/config.example.yaml",
		"../../examples/config.docker.yaml",
		"../../examples/config.weighted.yaml",
		"../../examples/config.routes.yaml",
	} {
		t.Run(filepath.Base(file), func(t *testing.T) {
			cfg, err := Load(file)
			if err != nil {
				t.Fatalf("Load(%s): %v", file, err)
			}
			if err := cfg.Validate(); err != nil {
				t.Fatalf("Validate(%s): %v", file, err)
			}
		})
	}
}

func TestLoadWithoutPathRequiresBackends(t *testing.T) {
	t.Setenv("LOADBEAR_LISTEN", ":8080")
	t.Setenv("LOADBEAR_LOG_LEVEL", "info")
	if _, err := Load(""); err == nil || !strings.Contains(err.Error(), "backends") {
		t.Fatalf("Load without path error = %v", err)
	}
}

func FuzzConfigParse(f *testing.F) {
	seeds := []string{
		"",
		"listen: \":8080\"\n",
		"backends:\n",
		"backends:\n  - url: http://127.0.0.1:8081\n    weight: 1\n",
		"health:\n  interval: soon\n",
		"proxy:\n  request_timeout_budget: -1s\n",
		"passive_health:\n  failure_threshold: 0\n",
		"backends: [[nested\n",
	}
	for _, seed := range seeds {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data string) {
		cfg := DefaultConfig()
		if err := yaml.Unmarshal([]byte(data), &cfg); err == nil {
			_ = cfg.Validate()
		}
	})
}
