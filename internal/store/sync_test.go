package store

import (
	"testing"
	"time"

	"github.com/example/cron-checker/internal/model"
)

func TestAutoRegisterAndDeleteAgent(t *testing.T) {
	s, ctx := testStore(t)

	// Agents register themselves by pushing reports (push model).
	id1, err := s.UpsertReport(ctx, report(entry(model.SourceSystemCrontab, "0 0 * * * /bin/true", 1)))
	if err != nil {
		t.Fatalf("upsert report: %v", err)
	}
	r2 := report(entry(model.SourceSystemCrontab, "0 0 * * * /bin/true", 1))
	r2.Hostname, r2.IP = "host2", "10.0.0.2"
	id2, err := s.UpsertReport(ctx, r2)
	if err != nil {
		t.Fatalf("upsert report 2: %v", err)
	}
	if id1 == id2 {
		t.Fatal("different hosts must get different agent ids")
	}

	// A report without hostname/ip is rejected.
	bad := report()
	bad.Hostname = ""
	if _, err := s.UpsertReport(ctx, bad); err == nil {
		t.Fatal("report without hostname must fail")
	}

	// Deleting an agent cascades to entries and snapshots.
	if err := s.DeleteAgent(ctx, id2); err != nil {
		t.Fatalf("delete agent: %v", err)
	}
	agents, err := s.ListAgents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(agents) != 1 || agents[0].Hostname != "host1" {
		t.Fatalf("agents after delete: %+v", agents)
	}
	entries, err := s.ListEntries(ctx, id1, EntryFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("host1 entries = %d, want 1", len(entries))
	}
	if err := s.DeleteAgent(ctx, id2); err == nil {
		t.Fatal("deleting a missing agent must fail")
	}
}

func TestMarkStaleAgentsOffline(t *testing.T) {
	s, ctx := testStore(t)

	id, err := s.UpsertReport(ctx, report(entry(model.SourceSystemCrontab, "0 0 * * * /bin/true", 1)))
	if err != nil {
		t.Fatalf("upsert report: %v", err)
	}

	// Fresh report: agent stays online.
	n, err := s.MarkStaleAgentsOffline(ctx, 15*time.Minute)
	if err != nil || n != 0 {
		t.Fatalf("fresh agent marked offline: n=%d err=%v", n, err)
	}

	// Age the last_seen_at beyond the threshold.
	old := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	if _, err := s.db.ExecContext(ctx, `UPDATE agents SET last_seen_at=? WHERE id=?`, old, id); err != nil {
		t.Fatal(err)
	}
	n, err = s.MarkStaleAgentsOffline(ctx, 15*time.Minute)
	if err != nil || n != 1 {
		t.Fatalf("stale agent: n=%d err=%v", n, err)
	}
	a, err := s.GetAgent(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if a.Status != model.AgentStatusOffline {
		t.Fatalf("status = %q, want offline", a.Status)
	}

	// A new report brings the agent back online.
	if _, err := s.UpsertReport(ctx, report(entry(model.SourceSystemCrontab, "0 0 * * * /bin/true", 1))); err != nil {
		t.Fatal(err)
	}
	a, _ = s.GetAgent(ctx, id)
	if a.Status != model.AgentStatusOnline {
		t.Fatalf("status after new report = %q, want online", a.Status)
	}
}

func TestListNewEntries(t *testing.T) {
	s, ctx := testStore(t)

	if _, err := s.UpsertReport(ctx, report(
		entry(model.SourceSystemCrontab, "0 0 * * * /bin/new-job", 1),
		entry(model.SourceCronD, "30 1 * * * root /opt/x", 1),
	)); err != nil {
		t.Fatalf("upsert report: %v", err)
	}

	newEntries, err := s.ListNewEntries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(newEntries) != 2 {
		t.Fatalf("new entries = %d, want 2: %+v", len(newEntries), newEntries)
	}
	for _, e := range newEntries {
		if e.Hostname != "host1" || e.IP != "10.0.0.1" {
			t.Errorf("agent labels wrong: %+v", e)
		}
	}

	// Ack one entry: only the remaining one is "new".
	if err := s.AckEntry(ctx, newEntries[0].ID); err != nil {
		t.Fatal(err)
	}
	newEntries, err = s.ListNewEntries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(newEntries) != 1 {
		t.Fatalf("new entries after ack = %d, want 1", len(newEntries))
	}
}
