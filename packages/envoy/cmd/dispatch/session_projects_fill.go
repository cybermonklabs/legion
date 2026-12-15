package main

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// sessionProjectsFillRetry is how long the fill of session_projects waits after a try that failed
// before it tries again.
const sessionProjectsFillRetry = time.Minute

// fillSessionProjects places each session of the stored events in the projects it acted in
// (access.FillSessionProjects) at every boot: the first fill where session_projects_filled holds
// no row, and otherwise the catch-up of the events a build without the live write stored since
// the last boot's fill. It logs at INFO the pairs it recorded and which of the two it ran. A try
// that fails is logged at WARN and made again after retry, until one commits or ctx ends.
func fillSessionProjects(ctx context.Context, pool *store.Pool, retry time.Duration) {
	for {
		pairs, full, err := fillSessionProjectsOnce(ctx, pool)
		switch {
		case err == nil && full:
			slog.Info("dispatch: filled session_projects from the stored session acts", "pairs", pairs)
			return
		case err == nil:
			slog.Info("dispatch: caught session_projects up with the session acts stored since the last fill", "pairs", pairs)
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

// fillSessionProjectsOnce is one try of fillSessionProjects: it reads the event log's safe
// horizon (events.Horizon), then runs the fill, which moves its cursor to that horizon, in a
// transaction on pool that commits once it has, rolled back where either fails.
func fillSessionProjectsOnce(ctx context.Context, pool *store.Pool) (int64, bool, error) {
	through, err := events.NewHorizon(pool).SafeOrAwait(ctx)
	if err != nil {
		return 0, false, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	pairs, full, err := access.FillSessionProjects(ctx, tx, through)
	if err != nil {
		return 0, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("commit: %w", err)
	}
	return pairs, full, nil
}
