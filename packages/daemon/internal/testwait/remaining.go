package testwait

import (
	"fmt"
	"testing"
	"time"

	shared "github.com/sjawhar/envoy/testwait"
)

// giveUpMargin is how long before the test binary's deadline a wait bounded by Remaining gives
// up: margin, the time the failing test's cleanups and its failure have to run in before Go's
// alarm panics the binary, the one Eventually and Until leave too.
const giveUpMargin = margin

// unboundedRemaining is Remaining's answer when the test binary has no deadline (-timeout 0):
// 1 << 60 ns, about 36 years, a span no wait reaches. Callers multiply it by small factors (a
// consumer's handler limit is intake.WindowsPerLimit ack waits, intake.HandlerLimitFor), so it
// leaves room in an int64 for up to seven times itself (eight times is 1 << 63, which wraps):
// multiplying 1 << 62 by 4 instead wraps to 0, so a limit using that value falls to its floor.
// Now plus seven times unboundedRemaining is still a time after now, as a read deadline or timer needs.
const unboundedRemaining = time.Duration(1 << 60)

// Remaining is how long a wait that begins now in t may last: the test binary's deadline, the one
// go test's -timeout sets, less giveUpMargin, less now; and unboundedRemaining under -timeout 0.
// A wait bounded by it ends on its fact or gives up 30 s before the deadline, never at a fixed
// span, so a fact that is merely slow on a loaded machine still passes, and a wait that gives up
// still leaves its test the margin to fail in and run its cleanups. With giveUpMargin or less
// left there is no span a wait could run on, so Remaining fails t there, on one line naming the
// deadline and the margin, and returns nothing; after that line comes the one a wait begun past
// its end prints (shared.Diagnostics): that its give-up is collateral, and the longest completed
// testwait wait recorded so far, or that none is recorded yet, then the goroutine stacks where no
// give-up of the binary has printed them yet. Otherwise the span it gives ends at the deadline less
// giveUpMargin, which is watched (shared.Watch): where a test fails after its wait gave up there,
// the watch's cleanup reads and prints the goroutine stacks. It calls t.Fatalf, so it must be
// called from the goroutine running the test.
func Remaining(t *testing.T) time.Duration {
	t.Helper()
	deadline, ok := t.Deadline()
	if !ok {
		return unboundedRemaining
	}
	left := time.Until(deadline)
	end := deadline.Add(-giveUpMargin)
	if left <= giveUpMargin {
		started := time.Now()
		text := fmt.Sprintf("testwait.Remaining: the test binary's deadline %s is %s away, less than the %s margin a wait leaves its test to fail in and run its cleanups",
			deadline.Format(time.RFC3339Nano), left.Round(time.Millisecond), giveUpMargin)
		fail(t, text, shared.Wait{Began: started, End: end, Spent: true, EndDescription: shared.DeadlineLess(giveUpMargin)})
	}
	shared.Watch(t, shared.Bound{Function: "Remaining", End: end, EndDescription: shared.DeadlineLess(giveUpMargin), Caller: packagePrefix})
	return left - giveUpMargin
}
