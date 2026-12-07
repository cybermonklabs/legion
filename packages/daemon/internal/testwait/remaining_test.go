package testwait

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// remainingChildEnv tells the re-executed test binary to run the child tests below, which skip in
// an ordinary run. The parent names the child it wants with -test.run.
const remainingChildEnv = "TESTWAIT_REMAINING_CHILD"

// remainingChildLeft is how far off the deadline is that the child of
// TestRemainingWithinTheMarginFailsTheTestByName plants where Remaining reads it (deadlineOf),
// read at Remaining's call: 10 s, less than giveUpMargin, so that call has less than the margin
// left however long the child took to reach it.
const remainingChildLeft = 10 * time.Second

// WholeRemaining is the time until the test binary's deadline less giveUpMargin, and Remaining is
// a share (Share) of it: read just before the call that time is no less than the answer, and read
// just after it no more. The reads and the answers come from one monotonic clock, so the bounds
// need no tolerance.
func TestWholeRemainingIsTheTimeToTheDeadlineLessTheMarginAndRemainingAShareOfIt(t *testing.T) {
	deadline, ok := t.Deadline()
	if !ok {
		t.Skip("the binary runs under -timeout 0, so there is no deadline to measure; TestUnderNoTimeoutRemainingHasNoEnd covers that")
	}
	most := time.Until(deadline) - giveUpMargin
	whole := WholeRemaining(t)
	share := Remaining(t)
	least := time.Until(deadline) - giveUpMargin
	if whole < least || whole > most {
		t.Fatalf("WholeRemaining = %s, want between %s and %s: the time to the deadline %s less %s",
			whole, least, most, deadline.Format(time.RFC3339Nano), giveUpMargin)
	}
	if share < least/Share || share > most/Share {
		t.Fatalf("Remaining = %s, want between %s and %s: a 1/%d share of the time to the deadline %s less %s",
			share, least/Share, most/Share, Share, deadline.Format(time.RFC3339Nano), giveUpMargin)
	}
}

// Under -timeout 0 the test binary has no deadline, and Remaining and WholeRemaining are a span no
// wait reaches.
func TestUnderNoTimeoutRemainingHasNoEnd(t *testing.T) {
	child := exec.Command(os.Args[0], "-test.run=^TestRemainingNoDeadlineChild$", "-test.timeout=0", "-test.v")
	child.Env = append(os.Environ(), remainingChildEnv+"=1")
	output, err := child.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "--- PASS: TestRemainingNoDeadlineChild (") {
		t.Fatalf("under -timeout 0 the child did not pass: %v\n%s", err, output)
	}
}

// TestRemainingNoDeadlineChild is the child of TestUnderNoTimeoutRemainingHasNoEnd, run under
// -timeout 0: Remaining and WholeRemaining are unboundedRemaining, and a deadline that far off is
// still after now, as a read deadline or a timer built from it needs. It runs only when the parent
// re-executes this binary.
func TestRemainingNoDeadlineChild(t *testing.T) {
	if os.Getenv(remainingChildEnv) == "" {
		t.Skip(remainingChildEnv + " is not set: this test is the child of TestUnderNoTimeoutRemainingHasNoEnd")
	}
	if deadline, ok := t.Deadline(); ok {
		t.Fatalf("the child has the deadline %s; it was meant to run under -timeout 0", deadline.Format(time.RFC3339Nano))
	}
	got := Remaining(t)
	if got != unboundedRemaining {
		t.Fatalf("under -timeout 0 Remaining = %s, want %s, a span no wait reaches", got, unboundedRemaining)
	}
	if whole := WholeRemaining(t); whole != unboundedRemaining {
		t.Fatalf("under -timeout 0 WholeRemaining = %s, want %s, a span no wait reaches", whole, unboundedRemaining)
	}
	if now := time.Now(); !now.Add(4 * got).After(now) {
		t.Fatalf("now plus four times Remaining's %s is %s, not after now %s", got, now.Add(4*got), now)
	}
}

// unboundedRemaining survives the small factors its callers multiply it by (a consumer's handler
// limit is intake.WindowsPerLimit ack waits): every product up to seven times it is still
// positive. 1 << 62 times 4 wraps an int64 to 0, which is what this row exists to catch.
func TestUnboundedRemainingStaysPositiveTimesASmallFactor(t *testing.T) {
	for factor := time.Duration(1); factor <= 7; factor++ {
		if product := factor * unboundedRemaining; product <= 0 {
			t.Errorf("%d times unboundedRemaining (%d ns) is %s, want a positive span", factor, int64(unboundedRemaining), product)
		}
	}
}

// Called with less than the margin left before the deadline, Remaining fails the test by name, on
// one line naming the deadline and the margin, and returns nothing a wait could run on: the line
// the child logs after Remaining returns never comes. The child plants a deadline
// remainingChildLeft away where Remaining reads it, and runs under the whole of what is left of
// this binary's own deadline (WholeRemaining), so its alarm is no end a slow child reaches before
// Remaining: a child that ran into its alarm waited in Remaining rather than failing.
func TestRemainingWithinTheMarginFailsTheTestByName(t *testing.T) {
	timeout := WholeRemaining(t)
	child := exec.Command(os.Args[0], "-test.run=^TestRemainingWithinTheMarginChild$", "-test.timeout="+timeout.String(), "-test.v")
	child.Env = append(os.Environ(), remainingChildEnv+"=1")
	output, err := child.CombinedOutput()
	text := string(output)
	if err == nil || !strings.Contains(text, "--- FAIL: TestRemainingWithinTheMarginChild (") {
		t.Fatalf("the child, its deadline planted %s away, was meant to fail; it did not (%v):\n%s", remainingChildLeft, err, text)
	}
	if strings.Contains(text, "panic: test timed out") {
		t.Fatalf("the child ran into its own alarm (-test.timeout %s) rather than failing at once:\n%s", timeout, text)
	}
	if strings.Contains(text, "Remaining returned") {
		t.Fatalf("Remaining returned within the margin rather than failing the test:\n%s", text)
	}
	var named string
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "testwait.Remaining: the test binary's deadline ") {
			named = line
		}
	}
	if named == "" || !strings.Contains(named, "less than the 30s margin") || !strings.Contains(named, "remaining_test.go:") {
		t.Fatalf("the child failed with no line from Remaining naming the deadline and the 30s margin at its caller's line:\n%s", text)
	}
}

// TestRemainingWithinTheMarginChild is the child of TestRemainingWithinTheMarginFailsTheTestByName.
// It plants a deadline remainingChildLeft away, so less than the margin is left when Remaining
// reads it. It runs only when the parent re-executes this binary.
func TestRemainingWithinTheMarginChild(t *testing.T) {
	if os.Getenv(remainingChildEnv) == "" {
		t.Skip(remainingChildEnv + " is not set: this test is the child of TestRemainingWithinTheMarginFailsTheTestByName")
	}
	deadlineOf = func(*testing.T) (time.Time, bool) { return time.Now().Add(remainingChildLeft), true }
	got := Remaining(t)
	t.Logf("Remaining returned %s", got)
}
