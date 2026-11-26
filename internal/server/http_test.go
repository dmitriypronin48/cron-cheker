package server

import (
	"context"
	"io"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/example/cron-checker/internal/model"
	"github.com/example/cron-checker/internal/store"
)

func testServerWithAgent(t *testing.T) (*Server, *store.Store, int64) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	ctx := context.Background()
	report := &model.AgentReport{
		AgentVersion: model.AgentVersion,
		Hostname:     "host1",
		IP:           "10.0.0.1",
		CollectedAt:  time.Now().UTC(),
		Timezone:     "UTC",
		Entries: []model.CronEntry{
			{Source: model.SourceCronWeekly, Path: "/etc/cron.weekly/test", User: "root", RawLine: "#!/bin/sh", LineNo: 1, Enabled: true},
			{Source: model.SourceCronWeekly, Path: "/etc/cron.weekly/test", User: "root", RawLine: "0 * * * * echo \"Helloy\"", LineNo: 2, Enabled: true},
			{Source: model.SourceSystemCrontab, Path: "/etc/crontab", User: "root", RawLine: "17 * * * * root run-parts /etc/cron.hourly", LineNo: 2, Enabled: true},
		},
	}
	agentID, err := st.UpsertReport(ctx, report)
	if err != nil {
		t.Fatalf("upsert report: %v", err)
	}

	srv, err := NewServer(st, NewMetrics(st, nil), nil, testToken)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	return srv, st, agentID
}

const testToken = "test-token"

func TestAgentPageFoldsFileLinesIntoBlock(t *testing.T) {
	srv, _, agentID := testServerWithAgent(t)

	req := httptest.NewRequest("GET", "/agents/"+strconv.FormatInt(agentID, 10), nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	body, _ := io.ReadAll(rec.Body)
	html := string(body)

	// The two lines of /etc/cron.weekly/test must be folded into ONE block.
	if !strings.Contains(html, `id="block-`) {
		t.Error("file block row not rendered")
	}
	if !strings.Contains(html, "Ack all") {
		t.Error("Ack all button not rendered")
	}
	if !strings.Contains(html, "2 lines") {
		t.Error("line count not rendered")
	}
	if !strings.Contains(html, `echo &#34;Helloy&#34;`) && !strings.Contains(html, `echo "Helloy"`) {
		t.Error("file content line not rendered in block")
	}
	// The single-line /etc/crontab entry stays a plain row.
	if !strings.Contains(html, "run-parts /etc/cron.hourly") {
		t.Error("single entry row missing")
	}
}

func TestReportEndpoint(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	srv, err := NewServer(st, NewMetrics(st, nil), nil, testToken)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	payload := `{"agent_version":"0.2.0","hostname":"web1","ip":"10.1.2.3","collected_at":"2026-01-01T00:00:00Z","timezone":"UTC","entries":[{"source":"cron_d","path":"/etc/cron.d/x","user":"root","raw_line":"0 1 * * * /bin/job","line_no":1,"schedule":"","enabled":true}]}`

	// No token -> 401.
	req := httptest.NewRequest("POST", "/api/v1/report", strings.NewReader(payload))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Fatalf("no token: status = %d, want 401", rec.Code)
	}

	// Wrong token -> 401.
	req = httptest.NewRequest("POST", "/api/v1/report", strings.NewReader(payload))
	req.Header.Set("Authorization", "Bearer wrong")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Fatalf("wrong token: status = %d, want 401", rec.Code)
	}

	// Valid report -> 204, agent auto-registered.
	req = httptest.NewRequest("POST", "/api/v1/report", strings.NewReader(payload))
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 204 {
		t.Fatalf("valid report: status = %d, body: %s", rec.Code, rec.Body.String())
	}
	agents, err := st.ListAgents(context.Background())
	if err != nil || len(agents) != 1 {
		t.Fatalf("agents: %v %d", err, len(agents))
	}
	if agents[0].Hostname != "web1" || agents[0].Status != model.AgentStatusOnline || agents[0].EntriesCount != 1 {
		t.Fatalf("agent after report: %+v", agents[0])
	}

	// Malformed payload -> 400.
	req = httptest.NewRequest("POST", "/api/v1/report", strings.NewReader("{nope"))
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("malformed: status = %d, want 400", rec.Code)
	}
}

func TestSearchByHostnameAndUser(t *testing.T) {
	srv, _, _ := testServerWithAgent(t)

	for _, q := range []string{"host1", "10.0.0.1", "root", "Helloy"} {
		req := httptest.NewRequest("GET", "/api/v1/search?q="+q, nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("search %q: status = %d", q, rec.Code)
		}
		if rec.Body.String() == "[]\n" || rec.Body.String() == "[]" {
			t.Errorf("search %q returned no results", q)
		}
	}
}

func TestDeleteAgentEndpoint(t *testing.T) {
	srv, st, agentID := testServerWithAgent(t)

	req := httptest.NewRequest("DELETE", "/api/v1/agents/"+strconv.FormatInt(agentID, 10), nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 204 {
		t.Fatalf("delete: status = %d", rec.Code)
	}
	agents, err := st.ListAgents(context.Background())
	if err != nil || len(agents) != 0 {
		t.Fatalf("agents after delete: %v %d", err, len(agents))
	}

	// Deleting again -> 404.
	req = httptest.NewRequest("DELETE", "/api/v1/agents/"+strconv.FormatInt(agentID, 10), nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 404 {
		t.Fatalf("delete missing: status = %d, want 404", rec.Code)
	}
}

func TestAckBlockEndpoint(t *testing.T) {
	srv, st, agentID := testServerWithAgent(t)
	ctx := context.Background()

	entries, err := st.ListEntries(ctx, agentID, store.EntryFilter{Source: model.SourceCronWeekly})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entries))
	}
	var ids []string
	for _, e := range entries {
		ids = append(ids, strconv.FormatInt(e.ID, 10))
	}

	req := httptest.NewRequest("POST", "/api/v1/entries/ack-block", strings.NewReader("ids="+strings.Join(ids, ",")))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `id="block-`) {
		t.Error("block fragment not re-rendered")
	}

	entries, err = st.ListEntries(ctx, agentID, store.EntryFilter{Source: model.SourceCronWeekly})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Status != model.EntryStatusAcked || e.AckedAt == nil {
			t.Errorf("entry %d not acked: %+v", e.ID, e)
		}
	}
}
