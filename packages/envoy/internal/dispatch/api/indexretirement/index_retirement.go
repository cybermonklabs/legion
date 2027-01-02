package indexretirement

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const RetryInterval = time.Minute

// Run drops the indexes that the store retires once serving is closed, and tries again every retry until
// none of them stands or ctx ends.
func Run(ctx context.Context, database *store.Store, retry time.Duration, serving <-chan struct{}) {
	runIndexRetirementOn(ctx, clock.Real(), database.RetireIndexes, retry, serving)
}

func runIndexRetirementOn(ctx context.Context, c clock.Clock, retire func(context.Context) ([]string, error), retry time.Duration, serving <-chan struct{}) {
	select {
	case <-ctx.Done():
		return
	case <-serving:
	}
	started := time.Now()
	for {
		dropped, err := retire(ctx)
		switch {
		case err == nil:
			if len(dropped) != 0 {
				slog.Info(indexesRetiredLine, "dropped", dropped, "took", time.Since(started).String())
			}
			return
		case ctx.Err() != nil:
			return
		case errors.Is(err, store.ErrIndexRetirementHeld):
			slog.Info(indexRetirementHeldLine, "retry", retry.String())
		case errors.Is(err, store.ErrIndexRetirementBehindBuild):
			slog.Info(indexRetirementDeferredLine, "error", err, "dropped", dropped, "retry", retry.String())
		case errors.Is(err, store.ErrIndexRetirementDeferred):
			slog.Warn(indexRetirementDeferredLine, "error", err, "dropped", dropped, "retry", retry.String())
		case errors.Is(err, store.ErrIndexBuildGaveWay):
			slog.Info("dispatch: the index retirement gave way to a migration; trying again later", "dropped", dropped, "retry", retry.String())
		default:
			slog.Error(indexRetirementFailedLine, "error", err, "dropped", dropped, "retry", retry.String())
		}
		if c.Sleep(ctx, retry) != nil {
			return
		}
	}
}

const (
	indexesRetiredLine          = "dispatch: retired the indexes this release no longer reads"
	indexRetirementHeldLine     = "dispatch: another session holds the index retirement's advisory lock (another process's retirement, or a search index build); trying again later"
	indexRetirementDeferredLine = "dispatch: the retirement of an index is deferred behind maintenance of its table or an unavailable replacement; trying again later"
	indexRetirementFailedLine   = "dispatch: the retirement of the retired indexes failed; trying again later"
)
