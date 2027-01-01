package core

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const MaintenanceSweepBatch = 1000

type SweepCutoff struct {
	Clock clock.Clock `json:"-" dispatch:"private"`
	At    time.Time   `json:"-" dispatch:"private"`
}

type SweepCutoffKey struct{}

func WithSweepCutoff(ctx context.Context, c clock.Clock, interval time.Duration) (context.Context, context.CancelFunc) {
	cutoff := SweepCutoff{Clock: c, At: c.Now().Add(interval)}
	return c.WithDeadline(context.WithValue(ctx, SweepCutoffKey{}, cutoff), cutoff.At)
}

func SweepCutoffFrom(ctx context.Context) SweepCutoff {
	cutoff, _ := ctx.Value(SweepCutoffKey{}).(SweepCutoff)
	return cutoff
}

func SweepStopped(ctx context.Context) bool {
	cutoff := SweepCutoffFrom(ctx)
	return ctx.Err() != nil || (cutoff.Clock != nil && !cutoff.Clock.Now().Before(cutoff.At))
}

var ErrSweepCutoff = store.ErrSweepCutoff

const sweepCutOffLine = "dispatch: a pass ended before this sweep was done; a later pass goes on with it"

// RunSweep runs the sweep of a pass that sweep names, unless the pass has ended, and answers its
// error through SweepFailure.
func RunSweep(ctx context.Context, sweep string, run func() error) error {
	if SweepStopped(ctx) {
		return SweepFailure(ctx, sweep, ErrSweepCutoff)
	}
	return SweepFailure(ctx, sweep, run())
}

// SweepFailure is SweepPassError for the sweep that sweep names. It logs one line with that name
// where the end of the pass cut the sweep off, and none where the caller cancelled the pass, as a
// process that stops does.
func SweepFailure(ctx context.Context, sweep string, err error) error {
	if holdsSweepStop(ctx, err) && !errors.Is(ctx.Err(), context.Canceled) {
		slog.Warn(sweepCutOffLine, "sweep", sweep)
	}
	return SweepPassError(ctx, err)
}

type ownTimeError struct{ error }

// ownTime marks an error of a step that a sweep gave its own time, so the sweep's cutoff does not hide it.
func OwnTime(err error) error { return ownTimeError{err} }

func (e ownTimeError) Unwrap() error { return e.error }

func holdsSweepStop(ctx context.Context, err error) bool {
	if _, own := errors.AsType[ownTimeError](err); !own {
		return errors.Is(err, ErrSweepCutoff) || (ctx.Err() != nil && errors.Is(err, ctx.Err()))
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		return slices.ContainsFunc(joined.Unwrap(), func(member error) bool { return holdsSweepStop(ctx, member) })
	}
	_, itself := err.(ownTimeError)
	return !itself && holdsSweepStop(ctx, errors.Unwrap(err))
}

func SweepPassError(ctx context.Context, err error) error {
	if !holdsSweepStop(ctx, err) {
		return err
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var failed []error
		for _, member := range joined.Unwrap() {
			if failure := SweepPassError(ctx, member); failure != nil {
				failed = append(failed, failure)
			}
		}
		return errors.Join(failed...)
	}
	for wrapped := errors.Unwrap(err); wrapped != nil; wrapped = errors.Unwrap(wrapped) {
		if _, ok := wrapped.(interface{ Unwrap() []error }); ok {
			if SweepPassError(ctx, wrapped) != nil {
				return err
			}
			break
		}
	}
	return nil
}
