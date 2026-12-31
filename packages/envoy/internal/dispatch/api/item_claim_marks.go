package api

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const landedCommitsRetry = time.Second

// RunItemClaimMarks settles committed item repairs and landed commits at boot and after each notification or reconnect.
// It runs independently of key-fill completion, pause and pacing.
func RunItemClaimMarks(ctx context.Context, database *store.Store, wake <-chan struct{}) {
	c := clock.Real()
	retry := duty.Backoff{First: time.Second, Max: time.Minute}
	duty.RunWoken(ctx, duty.WokenLoop{Wake: wake, Clock: c, Pass: func(ctx context.Context) time.Time {
		marks := database.SettleItemClaimMarks(ctx, "")
		if marks != nil && ctx.Err() == nil {
			slog.Error("dispatch: pull request item repair marks remain for the worker's retry", "error", marks)
		}
		left, landed := database.SettleLandedCommits(ctx)
		if landed != nil && ctx.Err() == nil {
			slog.Error("dispatch: the rows of landed commits remain for the worker's retry", "error", landed)
		}
		if marks != nil || landed != nil {
			return c.Now().Add(retry.Next())
		}
		retry.Reset()
		if left != 0 {
			return c.Now().Add(landedCommitsRetry)
		}
		return time.Time{}
	}})
}
