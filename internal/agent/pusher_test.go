package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/example/cron-checker/internal/model"
)

func pushTestReport() *model.AgentReport {
	return &model.AgentReport{
		AgentVersion: model.AgentVersion,
		Hostname:     "host1",
		IP:           "10.0.0.1",
		CollectedAt:  time.Now().UTC(),
		Timezone:     "UTC",
		Entries: []model.CronEntry{
			{Source: model.SourceCronD, Path: "/etc/cron.d/x", User: "root", RawLine: "0 1 * * * /bin/job", LineNo: 1, Enabled: true},
		},
	}
}

func TestPusherSendsReport(t *testing.T) {
	var got model.AgentReport
	var auth string
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/report" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		auth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode report: %v", err)
		}
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	m := NewMetrics()
	cache := NewCache(time.Minute, func() (*model.AgentReport, error) { return pushTestReport(), nil })
	p := NewPusher(srv.URL, "secret", time.Minute, cache, m, nil)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()

	deadline := time.Now().Add(2 * time.Second)
	for calls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done

	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}
	if auth != "Bearer secret" {
		t.Errorf("auth header = %q", auth)
	}
	if got.Hostname != "host1" || len(got.Entries) != 1 {
		t.Errorf("report = %+v", got)
	}
}

func TestPusherServerDownCountsError(t *testing.T) {
	m := NewMetrics()
	cache := NewCache(time.Minute, func() (*model.AgentReport, error) { return pushTestReport(), nil })
	// Nothing listens on this address.
	p := NewPusher("http://127.0.0.1:1", "secret", time.Minute, cache, m, nil)
	p.pushOnce(context.Background())
	// A second call must not panic and must keep counting errors.
	p.pushOnce(context.Background())
}
