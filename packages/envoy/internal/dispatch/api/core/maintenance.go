package core

import (
	"context"
	"errors"

	"time"

	"github.com/sjawhar/envoy/clock"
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

var ErrSweepCutoff = errors.New("the sweep pass reached its cutoff")

type ownTimeError struct{ error }

// ownTime marks an error of a step that a sweep gave its own time, so the sweep's cutoff does not hide it.
func OwnTime(err error) error { return ownTimeError{err} }

func (e ownTimeError) Unwrap() error { return e.error }

func SweepPassError(ctx context.Context, err error) error {
	if !errors.Is(err, ErrSweepCutoff) && (ctx.Err() == nil || !errors.Is(err, ctx.Err())) {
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
	if _, ok := errors.AsType[ownTimeError](err); ok {
		return err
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
