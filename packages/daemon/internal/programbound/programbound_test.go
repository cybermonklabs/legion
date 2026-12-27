package programbound

import (
	"testing"
	"time"
)

func TestOfGivesARegisteredBoundTheSpanOrTheDeadlineUnlessATestSetIt(t *testing.T) {
	savedDeadline, savedSpan, savedReserve := deadline, span, reserve
	t.Cleanup(func() { SetDeadline(savedDeadline, savedSpan, savedReserve) })
	SetDeadline(time.Time{}, 0, 0)
	registeredBound, unregistered := 7*time.Second, 9*time.Second
	Register(&registeredBound)
	t.Cleanup(func() {
		mu.Lock()
		delete(registered, &registeredBound)
		mu.Unlock()
	})
	if got := Of(&registeredBound); got != 7*time.Second {
		t.Fatalf("Of with no deadline = %s, want the bound's own 7s", got)
	}

	SetDeadline(time.Now().Add(time.Hour), 2*time.Minute, 17*time.Second)
	if got := Of(&registeredBound); got != 2*time.Minute {
		t.Fatalf("Of under a deadline 1h away and a span of 2m = %s, want the span's 2m", got)
	}
	if got := Of(&unregistered); got != 9*time.Second {
		t.Fatalf("Of of an unregistered bound under a span = %s, want its own 9s", got)
	}

	end := time.Now().Add(10 * time.Minute)
	for _, spare := range []time.Duration{0, 17 * time.Second} {
		SetDeadline(end, time.Hour, spare)
		before := time.Now()
		got := Of(&registeredBound)
		after := time.Now()
		want := end.Add(-spare)
		if before.Add(got).After(want) || after.Add(got).Before(want) {
			t.Fatalf("Of under a deadline 10m away, a span of 1h and a reserve of %s ends between %s and %s, want %s",
				spare, before.Add(got), after.Add(got), want)
		}
	}
	if got := Of(&unregistered); got != 9*time.Second {
		t.Fatalf("Of of an unregistered bound under a deadline = %s, want its own 9s", got)
	}

	registeredBound = time.Second
	if got := Of(&registeredBound); got != time.Second {
		t.Fatalf("Of of a bound a test set to 1s, the deadline first = %s, want the test's 1s", got)
	}
	SetDeadline(time.Now().Add(time.Hour), 2*time.Minute, 17*time.Second)
	if got := Of(&registeredBound); got != time.Second {
		t.Fatalf("Of of a bound a test set to 1s, the span first = %s, want the test's 1s", got)
	}
}

func TestSetDeadlineRefusesADeadlineWithNoSpan(t *testing.T) {
	savedDeadline, savedSpan, savedReserve := deadline, span, reserve
	t.Cleanup(func() { SetDeadline(savedDeadline, savedSpan, savedReserve) })
	for _, within := range []time.Duration{0, -time.Second} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("SetDeadline(a deadline an hour away, %s, 0) did not panic", within)
				}
			}()
			SetDeadline(time.Now().Add(time.Hour), within, 0)
		}()
	}
}

//nolint:paralleltest // it changes programbound's process-wide deadline.
func TestSetDeadlineRefusesANegativeReserve(t *testing.T) {
	savedDeadline, savedSpan, savedReserve := deadline, span, reserve
	t.Cleanup(func() { SetDeadline(savedDeadline, savedSpan, savedReserve) })
	for _, end := range []time.Time{time.Time{}, time.Now().Add(time.Hour)} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("SetDeadline(%s, 1h, -1s) did not panic", end)
				}
			}()
			SetDeadline(end, time.Hour, -time.Second)
		}()
	}
}
