package clock_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestWithShownDeadlineShowsADeadlineWhereTheContextReportsNone(t *testing.T) {
	fake := clocktest.New(time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC))
	hidden, cancelHidden := fake.WithTimeout(context.Background(), time.Minute)
	defer cancelHidden()
	if _, has := hidden.Deadline(); has {
		t.Fatal("control: the fake's deadline context reports a deadline, so nothing here is shown one")
	}
	shown, release := clock.WithShownDeadline(hidden)
	defer release()
	if _, has := shown.Deadline(); !has {
		t.Fatal("a context that reports no deadline was shown none; want one shown")
	}
	if err := shown.Err(); err != nil {
		t.Fatalf("the shown context ended before the fake reached its deadline: %v", err)
	}
	fake.Advance(time.Minute)
	testwait.Receive(t, "the shown context to end once the fake reached its deadline", shown.Done())
	if err := shown.Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the shown context ended with %v, want the fake's context.DeadlineExceeded", err)
	}
}

func TestADeadlineSelectsItsWallBoundAcrossAllThreeStates(t *testing.T) {
	t.Run("specified end", func(t *testing.T) {
		end := time.Now().Add(-time.Hour)
		ctx, cancel := clock.DeadlineAt(end, true).WithWallDeadline(context.Background(), time.Hour)
		defer cancel()
		if got, bounded := ctx.Deadline(); !bounded || !got.Equal(end) {
			t.Fatalf("deadline = %v, bounded = %v; want exactly %v", got, bounded, end)
		}
		if err := ctx.Err(); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("an already-ended wall policy answered %v; want context.DeadlineExceeded", err)
		}
	})
	t.Run("explicitly unbounded preserves earlier cancellation", func(t *testing.T) {
		parent, cancelParent := context.WithCancel(context.Background())
		defer cancelParent()
		ctx, cancel := clock.DeadlineAt(time.Time{}, false).WithWallDeadline(parent, 0)
		defer cancel()
		if end, bounded := ctx.Deadline(); bounded {
			t.Fatalf("an explicitly unbounded wall policy added deadline %v", end)
		}
		if err := ctx.Err(); err != nil {
			t.Fatalf("an explicitly unbounded wall policy ended at the production timeout: %v", err)
		}
		cancelParent()
		testwait.Receive(t, "the unbounded child to follow its parent's cancellation", ctx.Done())
		if err := ctx.Err(); !errors.Is(err, context.Canceled) {
			t.Fatalf("the canceled parent's child answered %v; want context.Canceled", err)
		}
	})
	t.Run("unset uses the production wall timeout", func(t *testing.T) {
		before := time.Now()
		ctx, cancel := (clock.Deadline{}).WithWallDeadline(context.Background(), 0)
		defer cancel()
		after := time.Now()
		if end, bounded := ctx.Deadline(); !bounded || end.Before(before) || end.After(after) {
			t.Fatalf("production deadline = %v, bounded = %v; want between %v and %v", end, bounded, before, after)
		}
		if err := ctx.Err(); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the zero production wall timeout answered %v; want context.DeadlineExceeded", err)
		}
	})
}
