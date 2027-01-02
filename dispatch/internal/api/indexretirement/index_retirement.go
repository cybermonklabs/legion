package indexretirement

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

const RetryInterval = time.Minute

// Run drops the retired indexes, then what the older search upkeep left. The second waits for the first
// because both take store.IndexRetirementLockKey and drop indexes of embeddings.
func Run(ctx context.Context, database *store.Store, retry time.Duration, serving <-chan struct{}) {
	runIndexRetirementOn(ctx, clock.Real(), database.RetireIndexes, retry, serving)
	runUpkeepRetirementOn(ctx, clock.Real(), database.RetireSearchUpkeep, retry, serving)
}

func runIndexRetirementOn(ctx context.Context, c clock.Clock, retire func(context.Context) ([]string, error), retry time.Duration, serving <-chan struct{}) {
	runRetirementOn(ctx, c, retire, retry, serving, indexesRetiredLine, indexRetirementFailedLine)
}

func runUpkeepRetirementOn(ctx context.Context, c clock.Clock, retire func(context.Context) ([]string, error), retry time.Duration, serving <-chan struct{}) {
	runRetirementOn(ctx, c, retire, retry, serving, upkeepRetiredLine, upkeepRetirementFailedLine)
}

func runRetirementOn(ctx context.Context, c clock.Clock, retire func(context.Context) ([]string, error), retry time.Duration, serving <-chan struct{}, retired, failed string) {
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
				slog.Info(retired, "dropped", dropped, "took", time.Since(started).String())
			}
			return
		case ctx.Err() != nil:
			return
		case errors.Is(err, store.ErrIndexRetirementHeld):
			slog.Info(indexRetirementHeldLine, "retry", retry.String())
		case errors.Is(err, store.ErrIndexRetirementBehindBuild):
			slog.Info(indexRetirementDeferredLine, "error", err, "dropped", dropped, "retry", retry.String())
		case errors.Is(err, store.ErrSearchUpkeepNotActivated):
			slog.Info(upkeepRetirementWaitsLine, "retry", retry.String())
		case errors.Is(err, store.ErrIndexRetirementDeferred):
			slog.Warn(indexRetirementDeferredLine, "error", err, "dropped", dropped, "retry", retry.String())
		case errors.Is(err, store.ErrIndexBuildGaveWay):
			slog.Info("dispatch: the index retirement gave way to a migration; trying again later", "dropped", dropped, "retry", retry.String())
		case errors.Is(err, store.ErrUpkeepColumnIndexed):
			slog.Warn(upkeepRetirementIndexedLine, "error", err, "dropped", dropped, "retry", retry.String())
		case errors.Is(err, store.ErrUpkeepRetirementDeferred):
			slog.Warn(upkeepRetirementDeferredLine, "error", err, "dropped", dropped, "retry", retry.String())
		default:
			slog.Error(failed, "error", err, "dropped", dropped, "retry", retry.String())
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

	upkeepRetiredLine            = "dispatch: retired the older search upkeep"
	upkeepRetirementWaitsLine    = "dispatch: the older search upkeep stays until search upkeep is activated; trying again later"
	upkeepRetirementDeferredLine = "dispatch: the retirement of the older search upkeep is deferred behind another session's lock, its own time limit or an index that an earlier release built again; trying again later"
	upkeepRetirementIndexedLine  = "dispatch: the retirement of the older search upkeep waits until someone drops an index that it does not drop itself and that reads one of its columns; trying again later"
	upkeepRetirementFailedLine   = "dispatch: the retirement of the older search upkeep failed; trying again later"
)
