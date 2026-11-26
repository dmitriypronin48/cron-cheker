package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// Pusher periodically collects the local cron state and pushes it to the
// central server (push model): POST {serverURL}/api/v1/report with the
// shared Bearer token. A failed push is retried on the next tick only —
// no retry storms.
type Pusher struct {
	serverURL string
	token     string
	interval  time.Duration
	cache     *CachedCollector
	client    *http.Client
	log       *slog.Logger
	metrics   *Metrics
}

// NewPusher creates a Pusher. interval is how often the report is collected
// and pushed; serverURL is the base URL of the cron-checker server.
func NewPusher(serverURL, token string, interval time.Duration, cache *CachedCollector, m *Metrics, logger *slog.Logger) *Pusher {
	if logger == nil {
		logger = slog.Default()
	}
	return &Pusher{
		serverURL: strings.TrimRight(serverURL, "/"),
		token:     token,
		interval:  interval,
		cache:     cache,
		client:    &http.Client{Timeout: 15 * time.Second},
		log:       logger,
		metrics:   m,
	}
}

// Run pushes immediately and then on every interval tick until ctx is cancelled.
func (p *Pusher) Run(ctx context.Context) {
	p.pushOnce(ctx)
	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.pushOnce(ctx)
		}
	}
}

// pushOnce collects (via the cache) and pushes one report.
func (p *Pusher) pushOnce(ctx context.Context) {
	report, err := p.cache.Get()
	if err != nil {
		p.log.WarnContext(ctx, "collect before push failed", "error", err)
		if report == nil {
			if p.metrics != nil {
				p.metrics.PushErrors.Inc()
			}
			return
		}
		// Push the stale report anyway: old data beats no data.
	}
	if err := p.push(ctx, report); err != nil {
		if p.metrics != nil {
			p.metrics.PushErrors.Inc()
		}
		p.log.WarnContext(ctx, "push report failed", "server", p.serverURL, "error", err)
		return
	}
	if p.metrics != nil {
		p.metrics.LastPushTimestamp.SetToCurrentTime()
	}
	p.log.DebugContext(ctx, "report pushed",
		"server", p.serverURL, "entries", len(report.Entries))
}

// push sends one report to the server.
func (p *Pusher) push(ctx context.Context, report any) error {
	body, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("marshal report: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		p.serverURL+"/api/v1/report", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.token)
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		return fmt.Errorf("server returned status %d", resp.StatusCode)
	}
	return nil
}
