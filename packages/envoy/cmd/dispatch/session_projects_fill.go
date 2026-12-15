package main

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// sessionProjectsFillRetry is how long the fill of session_projects waits after a try that failed
// before it tries again.
const sessionProjectsFillRetry = time.Minute

// fillSessionProjects fills session_projects from the stored session acts and writes
// session_projects_filled's row (access.FillSessionProjects) in one transaction on pool. It logs
// the pairs it recorded at INFO, or that the row was written already, by an earlier boot or
// another process. A try that fails is logged at WARN and made again after retry, until one
// commits or ctx ends.
func fillSessionProjects(ctx context.Context, pool *store.Pool, retry time.Duration) {
	for {
		pairs, alreadyFilled, err := fillSessionProjectsOnce(ctx, pool)
		switch {
		case err == nil && alreadyFilled:
			slog.Info("dispatch: session_projects is filled already; the fill wrote nothing")
			return
		case err == nil:
			slog.Info("dispatch: filled session_projects from the stored session acts", "pairs", pairs)
			return
		case ctx.Err() != nil:
			return
		}
		slog.Warn("dispatch: fill session_projects from the stored session acts; trying again", "error", err, "after", retry)
		select {
		case <-ctx.Done():
			return
		case <-time.After(retry):
		}
	}
}

// fillSessionProjectsOnce is one try of fillSessionProjects: a transaction on pool that the fill
// runs in and that commits once it has, rolled back where either fails.
func fillSessionProjectsOnce(ctx context.Context, pool *store.Pool) (int64, bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	pairs, alreadyFilled, err := access.FillSessionProjects(ctx, tx)
	if err != nil {
		return 0, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("commit: %w", err)
	}
	return pairs, alreadyFilled, nil
}
