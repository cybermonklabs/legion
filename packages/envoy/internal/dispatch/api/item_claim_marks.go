package api

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RunItemClaimMarks settles committed item repairs at boot and after each notification or reconnect.
// It runs independently of key-fill completion, pause and pacing.
func RunItemClaimMarks(ctx context.Context, database *store.Store, wake <-chan struct{}) {
	c := clock.Real()
	retry := duty.Backoff{First: time.Second, Max: time.Minute}
	duty.RunWoken(ctx, duty.WokenLoop{Wake: wake, Clock: c, Pass: func(ctx context.Context) time.Time {
		if err := database.SettleItemClaimMarks(ctx, ""); err != nil {
			if ctx.Err() == nil {
				slog.Error("dispatch: pull request item repair marks remain for the worker's retry", "error", err)
			}
			return c.Now().Add(retry.Next())
		}
		waits, err := database.OldestItemRename(ctx)
		if err != nil || waits > 0 {
			if ctx.Err() == nil {
				slog.Warn("dispatch: a save holds the name of a renamed repository, so its pull requests are counted at each read until the worker's retry",
					"oldest", waits, "error", err)
			}
			return c.Now().Add(retry.Next())
		}
		retry.Reset()
		return time.Time{}
	}})
}
