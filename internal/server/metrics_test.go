package server

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	prommodel "github.com/prometheus/client_model/go"

	"github.com/example/cron-checker/internal/model"
	"github.com/example/cron-checker/internal/store"
)

func findGauge(t *testing.T, families []*prommodel.MetricFamily, name string, labels map[string]string) (float64, bool) {
	t.Helper()
	for _, f := range families {
		if f.GetName() != name {
			continue
		}
		for _, m := range f.GetMetric() {
			match := true
			for k, v := range labels {
				found := false
				for _, lp := range m.GetLabel() {
					if lp.GetName() == k && lp.GetValue() == v {
						found = true
						break
					}
				}
				if !found {
					match = false
					break
				}
			}
			if match {
				return m.GetGauge().GetValue(), true
			}
		}
	}
	return 0, false
}

func pushReport(t *testing.T, st *store.Store, hostname, ip string, entries ...model.CronEntry) int64 {
	t.Helper()
	id, err := st.UpsertReport(context.Background(), &model.AgentReport{
		AgentVersion: model.AgentVersion,
		Hostname:     hostname,
		IP:           ip,
		CollectedAt:  time.Now().UTC(),
		Timezone:     "UTC",
		Entries:      entries,
	})
	if err != nil {
		t.Fatalf("upsert report: %v", err)
	}
	return id
}

func TestNewEntryMetricAggregatesPerFile(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	// A multi-line script: all its lines must produce ONE series per file.
	agentID := pushReport(t, st, "host1", "10.0.0.1",
		model.CronEntry{Source: model.SourceCronHourly, Path: "/etc/cron.hourly/script", User: "root", RawLine: "#!/bin/sh", LineNo: 1, Enabled: true},
		model.CronEntry{Source: model.SourceCronHourly, Path: "/etc/cron.hourly/script", User: "root", RawLine: "echo a", LineNo: 2, Enabled: true},
		model.CronEntry{Source: model.SourceCronHourly, Path: "/etc/cron.hourly/script", User: "root", RawLine: "echo b", LineNo: 3, Enabled: true},
	)

	m := NewMetrics(st, nil)
	m.refresh(ctx)
	families, err := m.registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{"hostname": "host1", "ip": "10.0.0.1", "source": model.SourceCronHourly, "path": "/etc/cron.hourly/script"}
	v, ok := findGauge(t, families, "cron_checker_new_entry", labels)
	if !ok || v != 3 {
		t.Fatalf("new entry for the file should be 3, got %v (present=%v)", v, ok)
	}
	// No per-line series must exist.
	for _, f := range families {
		if f.GetName() != "cron_checker_new_entry" {
			continue
		}
		if len(f.GetMetric()) != 1 {
			t.Fatalf("want exactly 1 new_entry series, got %d", len(f.GetMetric()))
		}
	}

	// After Ack all the same series must stay exported with value 0.
	entries, err := st.ListEntries(ctx, agentID, store.EntryFilter{})
	if err != nil || len(entries) != 3 {
		t.Fatalf("entries: %v %v", entries, err)
	}
	var ids []int64
	for _, e := range entries {
		ids = append(ids, e.ID)
	}
	if _, err := st.AckEntries(ctx, ids); err != nil {
		t.Fatal(err)
	}
	m.refresh(ctx)
	families, err = m.registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	v, ok = findGauge(t, families, "cron_checker_new_entry", labels)
	if !ok || v != 0 {
		t.Fatalf("acked file should stay exported as 0, got %v (present=%v)", v, ok)
	}
}

func TestAgentsTotalHasHostnameIPLabels(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	pushReport(t, st, "web1", "10.0.0.1")
	pushReport(t, st, "db1", "10.0.0.2")
	// Take db1 offline.
	agents, err := st.ListAgents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range agents {
		if a.Hostname == "db1" {
			if err := st.MarkAgentOffline(ctx, a.ID); err != nil {
				t.Fatal(err)
			}
		}
	}

	m := NewMetrics(st, nil)
	m.refresh(ctx)
	families, err := m.registry.Gather()
	if err != nil {
		t.Fatal(err)
	}

	v, ok := findGauge(t, families, "cron_checker_agents_total",
		map[string]string{"hostname": "web1", "ip": "10.0.0.1", "status": model.AgentStatusOnline})
	if !ok || v != 1 {
		t.Fatalf("agents_total for web1/online should be 1, got %v (present=%v)", v, ok)
	}
	v, ok = findGauge(t, families, "cron_checker_agents_total",
		map[string]string{"hostname": "db1", "ip": "10.0.0.2", "status": model.AgentStatusOffline})
	if !ok || v != 1 {
		t.Fatalf("agents_total for db1/offline should be 1, got %v (present=%v)", v, ok)
	}
	// A stale series with the other status must not exist.
	if _, ok := findGauge(t, families, "cron_checker_agents_total",
		map[string]string{"hostname": "db1", "ip": "10.0.0.2", "status": model.AgentStatusOnline}); ok {
		t.Fatal("stale online series must not be present")
	}
}
