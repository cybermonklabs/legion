package programbound

import (
	"testing"
	"time"
)

// A registered bound is its own value until a deadline is set; then, while it holds its registered
// value, it is the span where the span comes first, and what is left of that deadline less the
// margin where that comes first, and a value a test set is kept under either. An unregistered bound
// is always its own value.
func TestOfGivesARegisteredBoundTheSpanOrTheDeadlineUnlessATestSetIt(t *testing.T) {
	savedDeadline, savedSpan := deadline, span
	t.Cleanup(func() { SetDeadline(savedDeadline, savedSpan) })
	SetDeadline(time.Time{}, 0)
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

	// The span comes first: a deadline an hour away, a span of 2 minutes.
	SetDeadline(time.Now().Add(time.Hour), 2*time.Minute)
	if got := Of(&registeredBound); got != 2*time.Minute {
		t.Fatalf("Of under a deadline 1h away and a span of 2m = %s, want the span's 2m", got)
	}
	if got := Of(&unregistered); got != 9*time.Second {
		t.Fatalf("Of of an unregistered bound under a span = %s, want its own 9s", got)
	}

	// The deadline comes first: a deadline 10 minutes away, a span of an hour.
	end := time.Now().Add(10 * time.Minute)
	SetDeadline(end, time.Hour)
	most := time.Until(end) - Margin
	if got := Of(&registeredBound); got > most || got < most-time.Minute {
		t.Fatalf("Of under a deadline 10m away and a span of 1h = %s, want what is left of the deadline less %s, at most %s", got, Margin, most)
	}
	if got := Of(&unregistered); got != 9*time.Second {
		t.Fatalf("Of of an unregistered bound under a deadline = %s, want its own 9s", got)
	}

	// A bound a test set keeps its value under the deadline and under the span.
	registeredBound = time.Second
	if got := Of(&registeredBound); got != time.Second {
		t.Fatalf("Of of a bound a test set to 1s, the deadline first = %s, want the test's 1s", got)
	}
	SetDeadline(time.Now().Add(time.Hour), 2*time.Minute)
	if got := Of(&registeredBound); got != time.Second {
		t.Fatalf("Of of a bound a test set to 1s, the span first = %s, want the test's 1s", got)
	}
}

// A deadline with no positive span is refused, so no test can give every bound a span of nothing.
func TestSetDeadlineRefusesADeadlineWithNoSpan(t *testing.T) {
	savedDeadline, savedSpan := deadline, span
	t.Cleanup(func() { SetDeadline(savedDeadline, savedSpan) })
	for _, within := range []time.Duration{0, -time.Second} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("SetDeadline(a deadline an hour away, %s) did not panic", within)
				}
			}()
			SetDeadline(time.Now().Add(time.Hour), within)
		}()
	}
}
