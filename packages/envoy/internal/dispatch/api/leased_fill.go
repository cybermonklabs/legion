package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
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

// finishLeasedFill runs the fill under its lease unless its record already reads done, which takes no
// lease.
func finishLeasedFill(ctx context.Context, c clock.Clock, leases duty.Leases, lease string, fill fillLoop) {
	done, err := fill.done(ctx)
	if err != nil {
		if ctx.Err() != nil || fill.progressRowGone(err) {
			return
		}
		slog.Error(fill.doneFailedLine, "error", err)
	}
	if !done {
		runLeasedFill(ctx, c, leases, lease, fill)
	}
}

func runLeasedFill(ctx context.Context, c clock.Clock, leases duty.Leases, lease string, fill fillLoop) {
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
		if finished || gone || ctx.Err() != nil {
			return
		}
		if fill.waitThenDone(ctx, c) {
			return
		}
	}
}

func (fill fillLoop) waitThenDone(ctx context.Context, c clock.Clock) bool {
	if c.Sleep(ctx, duty.Jittered(fill.retry)) != nil {
		return true
	}
	done, err := fill.done(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return true
		}
		if fill.progressRowGone(err) {
			return true
		}
		slog.Error(fill.doneFailedLine, "error", err)
		return false
	}
	return done
}

func (fill fillLoop) progressRowGone(err error) bool {
	if !errors.Is(err, fill.gone) {
		return false
	}
	slog.Error(fill.goneLine, "error", err, "progress_table", fill.table)
	return true
}
