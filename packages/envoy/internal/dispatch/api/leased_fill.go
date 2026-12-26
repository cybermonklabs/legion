package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type fillLoop struct {
	fill                                 func(context.Context) (int64, error)
	done                                 func(context.Context) (bool, error)
	retry                                time.Duration
	gone                                 error
	table                                string
	expectedRetry                        error
	failedLine, doneFailedLine, goneLine string
}

func runLeasedFill(ctx context.Context, c clock.Clock, leases duty.Leases, lease string, fill fillLoop) bool {
	for {
		finished, gone := false, false
		duty.Exclusive(ctx, nil, leases, lease, time.Time{}, 0, func(ctx context.Context) {
			rows, err := fill.fill(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				if gone = fill.progressRowGone(err); gone {
					return
				}
				if !errors.Is(err, fill.expectedRetry) {
					slog.Error(fill.failedLine, "error", err, "rows", rows)
				}
				return
			}
			finished = true
		})
		if ctx.Err() != nil || gone {
			return false
		}
		if finished {
			return true
		}
		if done, stop := fill.waitThenDone(ctx, c); stop {
			return done
		}
	}
}

func (fill fillLoop) waitThenDone(ctx context.Context, c clock.Clock) (done, stop bool) {
	if c.Sleep(ctx, duty.Jittered(fill.retry)) != nil {
		return false, true
	}
	done, err := fill.done(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return false, true
		}
		if fill.progressRowGone(err) {
			return false, true
		}
		slog.Error(fill.doneFailedLine, "error", err)
		return false, false
	}
	return done, done
}

func (fill fillLoop) progressRowGone(err error) bool {
	if !errors.Is(err, fill.gone) {
		return false
	}
	slog.Error(fill.goneLine, "error", err, "progress_table", fill.table)
	return true
}

const unleasedFillRetry = 30 * time.Second

func runUnleasedFill(ctx context.Context, c clock.Clock, database *store.Store, pass *store.CursorFill) {
	fill := fillLoop{
		fill:           func(ctx context.Context) (int64, error) { return pass.Run(ctx, database) },
		done:           func(ctx context.Context) (bool, error) { return pass.Done(ctx, database) },
		retry:          unleasedFillRetry,
		gone:           pass.Gone(),
		table:          pass.Table(),
		failedLine:     "dispatch: the " + pass.Name() + " fill failed",
		doneFailedLine: "dispatch: reading whether the " + pass.Name() + " fill is finished failed",
		goneLine:       "dispatch: the " + pass.Name() + " fill has no progress row to record its place in, so this process will not try to fill again",
	}
	for {
		issues, err := fill.fill(ctx)
		if err == nil {
			return
		}
		if ctx.Err() != nil {
			return
		}
		if fill.progressRowGone(err) {
			return
		}
		slog.Error(fill.failedLine, "error", err, "issues", issues)
		if _, stop := fill.waitThenDone(ctx, c); stop {
			return
		}
	}
}
