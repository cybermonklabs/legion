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

func TestDurationScaleKeepsUnconfiguredDurations(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		scale clock.DurationScale
		want  time.Duration
	}{
		{0, 20 * time.Second},
		{1, 20 * time.Second},
		{16, 1250 * time.Millisecond},
	} {
		if got := row.scale.Duration(20 * time.Second); got != row.want {
			t.Errorf("scale %d: got %s, want %s", row.scale, got, row.want)
		}
	}
}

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
