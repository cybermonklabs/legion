package clock_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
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

func TestOutlastPassesItsParentsDeadlineByTheBoundAndEndsAsItsParentDid(t *testing.T) {
	t.Parallel()
	const bound = time.Minute
	// The bound and the later deadline are due at one moment, and one round sees only the order that the two come in.
	for range 32 {
		synctest.Test(t, func(t *testing.T) {
			parent, cancel := context.WithTimeout(t.Context(), time.Hour)
			defer cancel()
			ends, _ := parent.Deadline()
			longer, _, release := clock.Outlast(clock.Real(), parent, bound)
			defer release()
			if got, has := longer.Deadline(); !has || !got.Equal(ends.Add(bound)) {
				t.Errorf("the longer context's deadline is %v (has one: %t), want its parent's %v and the bound", got, has, ends)
			}
			time.Sleep(time.Hour + bound - time.Nanosecond)
			synctest.Wait()
			if parent.Err() == nil || longer.Err() != nil {
				t.Fatalf("just before its bound the longer context reads %v and its parent %v, want only the parent ended", longer.Err(), parent.Err())
			}
			time.Sleep(time.Nanosecond)
			synctest.Wait()
			if err := longer.Err(); err != context.DeadlineExceeded {
				t.Fatalf("the longer context ended with %v, want its parent's %v", err, parent.Err())
			}
		})
	}
}

func TestOutlastBeginsItsBoundOnceAndNeverAfterItsRelease(t *testing.T) {
	t.Parallel()
	const bound = time.Minute
	began := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	once := []time.Time{began.Add(bound)}
	for _, row := range []struct {
		name  string
		steps func(start, end, release func())
		armed []time.Time
		ended bool
	}{
		{"start, then the parent's end", func(start, end, _ func()) { start(); end() }, once, false},
		{"the parent's end, then start", func(start, end, _ func()) { end(); start() }, once, false},
		{"start, then release", func(start, _, release func()) { start(); release() }, once, true},
		{"release alone", func(_, _, release func()) { release() }, nil, true},
		{"release, then the parent's end", func(_, end, release func()) { release(); end() }, nil, true},
		{"release, then start, as where release overtakes the parent's end", func(start, _, release func()) { release(); start() }, nil, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fake := clocktest.New(began)
				parent, end := context.WithCancel(t.Context())
				defer end()
				longer, start, release := clock.Outlast(fake, parent, bound)
				defer release()
				row.steps(start, end, release)
				synctest.Wait()
				if armed := fake.Armed(); !slices.EqualFunc(armed, row.armed, time.Time.Equal) {
					t.Errorf("the clock holds the deadlines %v, want %v", armed, row.armed)
				}
				if err := longer.Err(); row.ended != (err != nil) {
					t.Errorf("the longer context reads %v, want it ended: %t", err, row.ended)
				}
			})
		})
	}
}
