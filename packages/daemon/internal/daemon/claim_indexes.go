package daemon

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/backoff"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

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

func claimIndexPause(attempt int) time.Duration {
	return min(claimIndexRetryFirst<<min(max(attempt-1, 0), 6), claimIndexRetryMax)
}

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
