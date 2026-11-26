package server

import (
	"context"
	"log/slog"
	"time"

	"github.com/example/cron-checker/internal/store"
)

// OfflineLoop periodically marks agents as offline when their last report is
// older than offlineAfter. Runs once a minute until ctx is cancelled.
func OfflineLoop(ctx context.Context, st *store.Store, offlineAfter time.Duration, log *slog.Logger) {
	if log == nil {
		log = slog.Default()
	}
	if offlineAfter <= 0 {
		offlineAfter = 15 * time.Minute
	}
	do := func() {
		cctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		n, err := st.MarkStaleAgentsOffline(cctx, offlineAfter)
		if err != nil {
			log.WarnContext(cctx, "mark stale agents offline failed", "error", err)
			return
		}
		if n > 0 {
			log.InfoContext(cctx, "agents marked offline", "count", n, "offline_after", offlineAfter.String())
		}
	}
	do()
	ticker := time.NewTicker(time.Minute)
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
