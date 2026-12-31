package api

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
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

func keyFillWait(share float64, walBytesPerSecond int64, elapsed time.Duration, walBytes int64) time.Duration {
	return FillPacing{Duty: share, WALBytesPerSecond: walBytesPerSecond}.pause(elapsed, walBytes)
}

type fillLoop struct {
	fill                                 func(context.Context) (int64, error)
	done                                 func(context.Context) (bool, error)
	again                                bool
	gone                                 error
	table                                string
	expectedRetry                        error
	failedLine, doneFailedLine, goneLine string
}

func runLeasedFill(ctx context.Context, c clock.Clock, leases duty.Leases, lease string, retry time.Duration, fill fillLoop) {
	for {
		finished, gone := tryLeasedFill(ctx, leases, lease, fill)
		if gone || finished && !fill.again || ctx.Err() != nil {
			return
		}
		if !fill.waitUntilOwed(ctx, c, retry) {
			return
		}
	}
}

func (fill fillLoop) waitUntilOwed(ctx context.Context, c clock.Clock, retry time.Duration) bool {
	for {
		if c.Sleep(ctx, duty.Jittered(retry)) != nil {
			return false
		}
		owed, gone := fill.owed(ctx)
		if owed || gone || !fill.again || ctx.Err() != nil {
			return owed
		}
	}
}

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
