package testwait

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// remainingChildEnv tells the re-executed test binary to run the child below, which skips in an
// ordinary run. The parent names the child with -test.run.
const remainingChildEnv = "TESTWAIT_REMAINING_CHILD"

// remainingChildLeft is how far off the deadline is that the child of
// TestRemainingWithinTheMarginFailsTheTestByName plants where Remaining reads it (deadlineOf),
// read at Remaining's call: 10 s, less than giveUpMargin, so that call has less than the margin
// left however long the child took to reach it.
const remainingChildLeft = 10 * time.Second

// Called with less than the margin left before the deadline, Remaining fails the test by name, on
// one line naming the deadline and the margin, and returns nothing a wait could run on: the line
// the child logs after Remaining returns never comes. The child plants a deadline
// remainingChildLeft away where Remaining reads it, and runs under what is left of this binary's
// own deadline, so its alarm is no end a slow child reaches before Remaining: a child that ran
// into its alarm waited in Remaining rather than failing.
func TestRemainingWithinTheMarginFailsTheTestByName(t *testing.T) {
	timeout := Remaining(t)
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
