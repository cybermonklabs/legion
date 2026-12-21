package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// IndexRetirementRetry is how long the retirement of the retired indexes waits before it tries
// again after a try that another process held off (store.ErrIndexRetirementHeld), that it deferred
// (store.ErrIndexRetirementDeferred) or that failed. A minute, as the search index build's: what
// holds it off is maintenance of the table, a vacuum or a rebuild of minutes to hours, or another
// process dropping the same index, and one try a minute costs one read of the catalog.
const IndexRetirementRetry = time.Minute

// RunIndexRetirement drops the indexes this release retires (store.RetireIndexes) once the process
// serves, which serving's close says, and never before, so the retirement holds neither the boot
// nor the process's readiness. It tries until a try drops what is owed or finds nothing owed,
// whichever process dropped it, or ctx ends. A try another process held off is logged at INFO, one
// it deferred (store.ErrIndexRetirementDeferred: past a lock bound, after a deadlock with a
// maintenance rebuild, behind an index build of the table, or with an index that stands again after
// its drop) at WARN, and one that failed at ERROR; each is tried again retry later. The removal it
// completed is logged at INFO with the indexes it dropped. ctx ending is no failure: it is how the
// server stops the task, and a drop its end cuts short (pgx sends the backend a cancel) leaves its
// index standing, not valid, for the next try, this process's or the next boot's, to finish. A
// process killed outright sends no cancel, so the backend finishes a drop already sent and frees the
// retirement's key (store.RetireIndexes).
func RunIndexRetirement(ctx context.Context, database *store.Store, retry time.Duration, serving <-chan struct{}) {
	runIndexRetirementOn(ctx, clock.Real(), database.RetireIndexes, retry, serving)
}

// runIndexRetirementOn is RunIndexRetirement with its wait between tries on c and its try retire,
// so a test moves a fake to the next try and answers each try as it chooses.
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
		case errors.Is(err, store.ErrIndexRetirementDeferred):
			slog.Warn(indexRetirementDeferredLine, "error", err, "dropped", dropped, "retry", retry.String())
		default:
			slog.Error(indexRetirementFailedLine, "error", err, "dropped", dropped, "retry", retry.String())
		}
		if c.Sleep(ctx, retry) != nil {
			return
		}
	}
}

// The lines RunIndexRetirement writes: the removal it completed, a try another process held off, a
// try it deferred and a try that failed.
const (
	indexesRetiredLine          = "dispatch: retired the indexes this release no longer reads"
	indexRetirementHeldLine     = "dispatch: another session holds the index retirement's advisory lock (another process retiring the indexes); trying again later"
	indexRetirementDeferredLine = "dispatch: the retirement of an index is deferred behind maintenance of its table; trying again later"
	indexRetirementFailedLine   = "dispatch: the retirement of the retired indexes failed; trying again later"
)
