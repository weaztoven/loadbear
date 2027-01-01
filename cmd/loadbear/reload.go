package main

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/weaztoven/loadbear/internal/backend"
	"github.com/weaztoven/loadbear/internal/balancer"
	"github.com/weaztoven/loadbear/internal/config"
	"github.com/weaztoven/loadbear/internal/health"
	"github.com/weaztoven/loadbear/internal/proxy"
)

type reloadManager struct {
	mu                      sync.Mutex
	configPath              string
	circuitFailureThreshold int
	circuitCooldown         time.Duration
	handler                 *proxy.Handler
	healthChecker           *health.Checker
	logger                  *slog.Logger
	tlsRuntime              *tlsRuntime
	redirectHandler         *redirectHTTPHandler
}

func newReloadManager(configPath string, cfg *config.Config, handler *proxy.Handler, checker *health.Checker, logger *slog.Logger) *reloadManager {
	if logger == nil {
		logger = slog.Default()
	}
	return &reloadManager{
		configPath:              configPath,
		circuitFailureThreshold: cfg.Proxy.CircuitFailureThreshold,
		circuitCooldown:         cfg.Proxy.CircuitCooldown.Duration(),
		handler:                 handler,
		healthChecker:           checker,
		logger:                  logger,
	}
}

func (m *reloadManager) ReloadFromFile() error {
	updated, err := config.Load(m.configPath)
	if err != nil {
		m.logger.Error("configuration reload rejected", "path", m.configPath, "error", err)
		return err
	}
	return m.Reload(updated)
}

func (m *reloadManager) Reload(updated *config.Config) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if updated == nil {
		err := fmt.Errorf("reload config is nil")
		m.logger.Error("configuration reload rejected", "error", err)
		return err
	}
	if err := updated.Validate(); err != nil {
		m.logger.Error("configuration reload rejected", "error", err)
		return err
	}
	strategy, err := balancer.New(updated.Strategy)
	if err != nil {
		m.logger.Error("configuration reload rejected", "error", err)
		return err
	}
	healthConfig := updated.Health
	if healthConfig.Path == "" {
		healthConfig.Path = config.DefaultHealthPath
	}
	healthSettingsChanged := !sameHealthSettings(m.healthChecker, healthConfig)

	existing := make(map[string]*backend.Backend)
	for _, current := range m.handler.CurrentBackends() {
		if current != nil {
			existing[current.URL.String()] = current
		}
	}
	newBackends := make([]*backend.Backend, 0, len(updated.Backends))
	weightUpdates := make(map[*backend.Backend]int)
	unchanged := 0
	for _, item := range updated.Backends {
		candidate, err := backend.New(item.URL, item.Weight)
		if err != nil {
			m.logger.Error("configuration reload rejected", "url", item.URL, "error", err)
			return err
		}
		if current, ok := existing[candidate.URL.String()]; ok {
			newBackends = append(newBackends, current)
			weightUpdates[current] = item.Weight
			current.ConfigurePassiveHealth(updated.PassiveHealth.Enabled,
				updated.PassiveHealth.FailureThreshold,
				updated.PassiveHealth.EjectionCooldown.Duration())
			delete(existing, candidate.URL.String())
			unchanged++
			continue
		}
		candidate.CircuitFailureThreshold = m.circuitFailureThreshold
		candidate.CircuitCooldown = m.circuitCooldown
		candidate.ConfigurePassiveHealth(updated.PassiveHealth.Enabled,
			updated.PassiveHealth.FailureThreshold,
			updated.PassiveHealth.EjectionCooldown.Duration())
		newBackends = append(newBackends, candidate)
	}
	added := len(newBackends) - unchanged
	removed := len(existing)
	routeRegistry := make(map[string]*backend.Backend)
	for i, item := range updated.Backends {
		name := strings.TrimSpace(item.Name)
		if name != "" && i < len(newBackends) {
			routeRegistry[name] = newBackends[i]
		}
	}
	routes, err := proxy.NewRouteTable(updated, routeRegistry)
	if err != nil {
		m.logger.Error("configuration reload rejected", "error", err)
		return err
	}

	if healthSettingsChanged && m.healthChecker != nil {
		m.healthChecker.Stop()
	}
	m.handler.ReplaceBackendSetAndRoutes(newBackends, strategy, weightUpdates, routes)
	m.handler.ConfigureRequestTimeoutBudget(updated.Proxy.RequestTimeoutBudget.Duration())
	m.handler.ConfigureConfig(updated)
	if m.redirectHandler != nil {
		m.redirectHandler.Configure(updated.Proxy.TLS.Listen != "" && updated.Proxy.TLS.RedirectHTTP,
			updated.Proxy.TLS.Listen)
	}
	if m.tlsRuntime != nil {
		if err := m.tlsRuntime.Reload(updated.Proxy.TLS); err != nil {
			m.logger.Error("TLS configuration reload rejected", "error", err)
			return err
		}
	}
	if healthSettingsChanged {
		m.healthChecker = health.New(newBackends, healthConfig.Path, healthConfig.Interval.Duration(),
			healthConfig.Timeout.Duration(), healthConfig.HealthyThreshold, healthConfig.UnhealthyThreshold, m.logger)
		m.healthChecker.Start()
	} else if m.healthChecker != nil {
		m.healthChecker.SetBackends(newBackends)
	}
	m.logger.Info("backend list reloaded", "added", added, "removed", removed, "unchanged", unchanged, "strategy", updated.Strategy)
	return nil
}

func sameHealthSettings(checker *health.Checker, updated config.HealthConfig) bool {
	if checker == nil {
		return false
	}
	return checker.Path == updated.Path &&
		checker.Interval == updated.Interval.Duration() &&
		checker.Timeout == updated.Timeout.Duration() &&
		checker.HealthyThreshold == updated.HealthyThreshold &&
		checker.UnhealthyThreshold == updated.UnhealthyThreshold
}

func (m *reloadManager) StopHealthChecker() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.healthChecker != nil {
		m.healthChecker.Stop()
		m.healthChecker = nil
	}
}
