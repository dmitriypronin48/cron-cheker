package server

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/example/cron-checker/internal/model"
	"github.com/example/cron-checker/internal/store"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Metrics holds all prometheus metrics and refreshes store-backed gauges on scrape.
type Metrics struct {
	registry *prometheus.Registry
	store    *store.Store
	log      *slog.Logger

	agentsTotal   *prometheus.GaugeVec
	agentUp       *prometheus.GaugeVec
	agentLastSeen *prometheus.GaugeVec
	entriesTotal  *prometheus.GaugeVec
	newEntries    *prometheus.GaugeVec
	newEntry      *prometheus.GaugeVec
	reportsTotal  *prometheus.CounterVec
	reportErrors  prometheus.Counter

	mu              sync.Mutex
	knownNewEntries map[newEntryKey]bool // label combos ever reported as new; kept at 0 afterwards
}

// NewMetrics creates a Metrics bound to its own registry.
func NewMetrics(st *store.Store, log *slog.Logger) *Metrics {
	if log == nil {
		log = slog.Default()
	}
	m := &Metrics{
		store:           st,
		log:             log,
		knownNewEntries: map[newEntryKey]bool{},
		agentsTotal: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "cron_checker",
			Name:      "agents_total",
			Help:      "Agents by hostname, ip and status (1 for the current status).",
		}, []string{"hostname", "ip", "status"}),
		agentUp: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "cron_checker",
			Name:      "agent_up",
			Help:      "Whether the agent is online (1) or offline (0).",
		}, []string{"hostname", "ip"}),
		agentLastSeen: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "cron_checker",
			Name:      "agent_last_seen_timestamp",
			Help:      "Unix timestamp of the last received agent report.",
		}, []string{"hostname", "ip"}),
		entriesTotal: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "cron_checker",
			Name:      "entries_total",
			Help:      "Number of cron entries by agent, source and status.",
		}, []string{"hostname", "source", "status"}),
		newEntries: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "cron_checker",
			Name:      "new_entries_24h",
			Help:      "Number of entries first seen within the last 24h, unacked.",
		}, []string{"hostname"}),
		newEntry: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "cron_checker",
			Name:      "new_entry",
			Help:      "Number of cron entries first seen within the last 24h (unacked) per agent/source/file. Drops to 0 after Ack or after 24h; the series is kept.",
		}, []string{"hostname", "ip", "source", "path"}),
		reportsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "cron_checker",
			Name:      "reports_total",
			Help:      "Number of agent reports received per agent.",
		}, []string{"hostname"}),
		reportErrors: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "cron_checker",
			Name:      "report_errors_total",
			Help:      "Number of agent reports rejected due to malformed payload or storage errors.",
		}),
	}
	m.registry = prometheus.NewRegistry()
	m.registry.MustRegister(
		collectors.NewGoCollector(),
		m.agentsTotal, m.agentUp, m.agentLastSeen, m.entriesTotal,
		m.newEntries, m.newEntry, m.reportsTotal, m.reportErrors,
	)
	return m
}

// newEntryKey identifies one cron_checker_new_entry series (one file of one agent).
type newEntryKey struct {
	hostname, ip, source, path string
}

// IncReports increments the per-hostname received-reports counter.
func (m *Metrics) IncReports(hostname string) {
	m.reportsTotal.WithLabelValues(hostname).Inc()
}

// IncReportErrors increments the rejected-reports counter.
func (m *Metrics) IncReportErrors() {
	m.reportErrors.Inc()
}

// Handler returns an http.Handler serving /metrics, refreshing gauges first.
func (m *Metrics) Handler() http.Handler {
	inner := promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.refresh(r.Context())
		inner.ServeHTTP(w, r)
	})
}

// refresh reloads store-backed gauges. Called on each scrape.
func (m *Metrics) refresh(ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()

	agents, err := m.store.ListAgents(ctx)
	if err != nil {
		m.log.WarnContext(ctx, "metrics refresh: list agents", "error", err)
		return
	}

	// Per-agent status: 1 for the current status of each agent.
	m.agentsTotal.Reset()
	for _, a := range agents {
		m.agentsTotal.WithLabelValues(a.Hostname, a.IP, a.Status).Set(1)
	}

	m.agentUp.Reset()
	m.agentLastSeen.Reset()
	m.newEntries.Reset()
	for _, a := range agents {
		up := 0.0
		if a.Status == model.AgentStatusOnline {
			up = 1
		}
		m.agentUp.WithLabelValues(a.Hostname, a.IP).Set(up)
		if !a.LastSeenAt.IsZero() {
			m.agentLastSeen.WithLabelValues(a.Hostname, a.IP).Set(float64(a.LastSeenAt.Unix()))
		}
		m.newEntries.WithLabelValues(a.Hostname).Set(float64(a.NewCount))
	}

	m.entriesTotal.Reset()
	type key struct {
		host, source, status string
	}
	counts := map[key]int{}
	for _, a := range agents {
		entries, err := m.store.ListEntries(ctx, a.ID, store.EntryFilter{})
		if err != nil {
			m.log.WarnContext(ctx, "metrics refresh: list entries", "hostname", a.Hostname, "error", err)
			continue
		}
		for _, e := range entries {
			counts[key{a.Hostname, e.Source, e.Status}]++
		}
	}
	for k, n := range counts {
		m.entriesTotal.WithLabelValues(k.host, k.source, k.status).Set(float64(n))
	}

	newEntries, err := m.store.ListNewEntries(ctx)
	if err != nil {
		m.log.WarnContext(ctx, "metrics refresh: list new entries", "error", err)
	} else {
		// Aggregate per file: one series per (agent, source, path) with the
		// number of new entries in that file, so multi-line scripts do not
		// produce one series per line.
		current := make(map[newEntryKey]int, len(newEntries))
		for _, e := range newEntries {
			path := e.Path
			if path == "" {
				path = e.RawLine // e.g. systemd timers without a unit file
			}
			current[newEntryKey{hostname: e.Hostname, ip: e.IP, source: e.Source, path: path}]++
		}
		for k, n := range current {
			m.newEntry.WithLabelValues(k.hostname, k.ip, k.source, k.path).Set(float64(n))
		}
		// Series seen before but no longer new (acked or older than 24h)
		// stay exported with value 0 instead of disappearing.
		for k := range m.knownNewEntries {
			if _, ok := current[k]; !ok {
				m.newEntry.WithLabelValues(k.hostname, k.ip, k.source, k.path).Set(0)
			}
		}
		for k := range current {
			m.knownNewEntries[k] = true
		}
	}
}

// CleanupLoop runs store cleanup once an hour until ctx is cancelled.
func CleanupLoop(ctx context.Context, st *store.Store, snapshotRetentionDays, removedRetentionHours int, log *slog.Logger) {
	if log == nil {
		log = slog.Default()
	}
	do := func() {
		cctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if err := st.Cleanup(cctx, snapshotRetentionDays, removedRetentionHours); err != nil {
			log.WarnContext(cctx, "cleanup failed", "error", err)
		}
	}
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			do()
		}
	}
}
