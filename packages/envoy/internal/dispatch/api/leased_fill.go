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

// runLeasedFill tries the fill under its lease until a pass finishes it or its record reads done, and
// answers whether the record is gone.
func runLeasedFill(ctx context.Context, c clock.Clock, leases duty.Leases, lease string, fill fillLoop) bool {
	for {
		finished, gone := tryLeasedFill(ctx, leases, lease, fill)
		if finished || gone || ctx.Err() != nil {
			return gone
		}
		if c.Sleep(ctx, duty.Jittered(fill.retry)) != nil {
			return false
		}
		if owed, gone := fill.owed(ctx); !owed {
			return gone
		}
	}
}

// tryLeasedFill makes one pass of the fill if no other process holds its lease.
func tryLeasedFill(ctx context.Context, leases duty.Leases, lease string, fill fillLoop) (finished, gone bool) {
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
	return finished, gone
}

// owed answers whether the fill's record still reads open, as it does for one that cannot be read, and
// whether the record is gone.
func (fill fillLoop) owed(ctx context.Context) (owed, gone bool) {
	done, err := fill.done(ctx)
	switch {
	case err == nil:
		return !done, false
	case ctx.Err() != nil:
		return false, false
	case fill.progressRowGone(err):
		return false, true
	}
	slog.Error(fill.doneFailedLine, "error", err)
	return true, false
}

func (fill fillLoop) progressRowGone(err error) bool {
	if !errors.Is(err, fill.gone) {
		return false
	}
	slog.Error(fill.goneLine, "error", err, "progress_table", fill.table)
	return true
}
