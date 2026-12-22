package testwait

import (
	"fmt"
	"testing"
	"time"

	shared "github.com/sjawhar/envoy/testwait"
)

// Remaining is how long a wait that begins now in t may last: until the end of its span
// (DefaultSpan, or the call's Span) from now, or until the test binary's deadline, the one go
// test's -timeout sets, less Margin, where that comes first; under -timeout 0, its span. A wait
// bounded by it ends on its fact or gives up at that end, so a fact that is merely slow on a
// loaded machine still passes, a fact that never comes fails within the span, and a wait that
// gives up still leaves its test the margin to fail in and run its cleanups. With Margin or less
// left of the deadline there is no span a wait could run on, so Remaining fails t there, on one
// line naming the deadline and the margin, and returns nothing; after that line comes the one a
// wait begun past its end prints (shared.Fail): that its give-up is collateral, and the longest
// completed testwait wait recorded so far, or that none is recorded yet, then the goroutine stacks
// where no give-up of the binary has printed them yet. Otherwise the end it gives is watched
// (shared.Watch): where a test fails after its wait gave up there, the watch's cleanup reads and
// prints the goroutine stacks, however long after that end the cleanup runs. It calls t.Fatalf, so
// it must be called from the goroutine running the test.
func Remaining(t *testing.T, spans ...Span) time.Duration {
	t.Helper()
	began := time.Now()
	deadline, limited := t.Deadline()
	end := endOf(t, "Remaining", spans, began, deadline.Add(-Margin), limited)
	if left := deadline.Sub(began); limited && left <= Margin {
		text := fmt.Sprintf("testwait.Remaining: the test binary's deadline %s is %s away, less than the %s margin a wait leaves its test to fail in and run its cleanups",
			deadline.Format(time.RFC3339Nano), left.Round(time.Millisecond), Margin)
		shared.Fail(t, text, shared.Wait{Began: began, End: end.at, EndDescription: end.description(Margin)})
	}
	shared.Watch(t, shared.Bound{Function: "Remaining", Began: began, End: end.at, EndDescription: end.description(Margin), Caller: packagePrefix})
	return end.at.Sub(began)
}
