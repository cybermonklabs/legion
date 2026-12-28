package api

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// FillPacing is the share of its own time that a background fill spends in batches, and the cluster
// write-ahead log rate that it paces to.
type FillPacing struct {
	Duty              float64
	WALBytesPerSecond int64
}

// FillMinDuty is the smallest Duty that a setting may give a fill.
const FillMinDuty = 0.001

func (p FillPacing) pause(elapsed time.Duration, walBytes int64) time.Duration {
	dutyWait := float64(elapsed) * (1/p.Duty - 1)
	walWait := float64(walBytes)/float64(p.WALBytesPerSecond)*float64(time.Second) - float64(elapsed)
	wait := max(dutyWait, walWait, 0)
	if wait >= math.MaxInt64 {
		return math.MaxInt64
	}
	return time.Duration(wait)
}

type fillLoop struct {
	fill                                 func(context.Context) (int64, error)
	done                                 func(context.Context) (bool, error)
	retry                                time.Duration
	gone                                 error
	table                                string
	expectedRetry                        error
	failedLine, doneFailedLine, goneLine string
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
		if fill.waitThenDone(ctx, c) {
			return
		}
	}
}
