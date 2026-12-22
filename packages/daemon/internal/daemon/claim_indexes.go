package daemon

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The pauses after failed attempts of the build of the indexes of claims (claimIndexPause): a
// minute after the first, doubled after each next one, up to an hour. Each attempt on
// production's table can read the whole heap before it fails, and an attempt that finds another
// daemon of the same database holding the build's key (store.ErrClaimIndexBuildHeld) builds
// nothing until that build ends.
const (
	claimIndexRetryFirst = time.Minute
	claimIndexRetryMax   = time.Hour
)

const (
	claimIndexBuildStarted = "legion daemon building the indexes of claims it does not hold valid, beside the serving API"
	claimIndexBuildEnded   = "legion daemon holds every index of claims valid"
	claimIndexBuildRetried = "legion daemon could not build the indexes of claims, and tries again"
	claimIndexBuildRefused = "legion daemon will not build the indexes of claims: a relation holds an index's name; drop or rename it, and the next boot builds the index"
)

// claimIndexPause is the pause after the attempt-th failed attempt in a row, from 1.
func claimIndexPause(attempt int) time.Duration {
	return min(claimIndexRetryFirst<<min(max(attempt-1, 0), 6), claimIndexRetryMax)
}

// buildClaimIndexes calls build, the store's BuildClaimIndexes, until an attempt succeeds or ctx
// ends, which the daemon's stop ends, with pause(n) after the n-th failed attempt in a row. serve
// starts it on every daemon once the API serves: the boot never waits for a build, which waits as
// long as the oldest snapshot does. It logs each attempt's start, and the end of one that succeeds
// with its duration, at INFO, and a failed attempt it tries again at WARN, with the error and the
// time of the next attempt. An attempt that finds an index's name held by another relation
// (store.ErrClaimIndexNameTaken) it logs at ERROR and does not try again: no attempt can end while
// that relation stands. An attempt that ctx's end stopped is no failure, and it logs none. It
// returns nothing, since an error from a goroutine of serve's group would stop serving.
func buildClaimIndexes(ctx context.Context, build func(context.Context) error, pause func(attempt int) time.Duration, log *slog.Logger) {
	for attempt := 1; ; attempt++ {
		began := time.Now()
		log.Info(claimIndexBuildStarted, "attempt", attempt)
		err := build(ctx)
		took := time.Since(began).String()
		switch {
		case err == nil:
			log.Info(claimIndexBuildEnded, "attempt", attempt, "took", took)
			return
		case ctx.Err() != nil:
			return
		case errors.Is(err, store.ErrClaimIndexNameTaken):
			log.Error(claimIndexBuildRefused, "attempt", attempt, "took", took, "error", err)
			return
		}
		wait := pause(attempt)
		log.Warn(claimIndexBuildRetried, "attempt", attempt, "took", took, "error", err, "next", time.Now().Add(wait))
		if backoff.Sleep(ctx, wait) != nil {
			return
		}
	}
}
