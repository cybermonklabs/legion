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

// If this test fails because it is brittle, delete it.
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

func TestOutlastGoesOnForTheBoundAndEndsWithItsParentsCause(t *testing.T) {
	const bound = time.Minute
	fake := clocktest.New(time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC))
	parent, end := context.WithCancelCause(t.Context())
	longer, _, release := clock.Outlast(fake, parent, bound)
	defer release()
	why := errors.New("the process stops")
	end(why)
	fake.AwaitArmedWhere(t, "the bound to begin at the parent's end", func(armed []time.Time) bool { return len(armed) == 1 })
	fake.Advance(bound - time.Nanosecond)
	if err := longer.Err(); err != nil {
		t.Fatalf("the longer context ended within its bound: %v", err)
	}
	fake.Advance(time.Nanosecond)
	testwait.Receive(t, "the longer context to end at its bound", longer.Done())
	if cause := context.Cause(longer); cause != why {
		t.Fatalf("the longer context ended with the cause %v, want its parent's: %v", cause, why)
	}
}
