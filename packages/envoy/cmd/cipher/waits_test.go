// packages/envoy/cmd/cipher/waits_test.go
//
// The waits this package's tests share. A test waits for a fact it expects: a line on a terminal,
// a process's end, a file, a request a fake saw. Such a wait has one bound, the moment every such
// wait gives up (waitsGaveUp, testwait.UntilGiveUp), and no span of its own. A row whose claim is
// that code honours a deadline of its own, or waits for nothing, times that code against its
// deadline instead, allowing for the time this process was held up meanwhile (requireOnTime,
// endsByItsDeadline, over testwait.StallMeter).
package main

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// waitMargin is how long before the test binary's deadline (go test's -timeout) every wait for a
// fact in these tests gives up, and that moment is the one bound they have (waitsGaveUp). A fact
// that comes ends its wait at once. A fact that never comes fails the test at that moment, with
// the wait's own text, which says what it waited for.
//
// No wait has a span of its own, because a span only says how fast this machine was at that
// moment. On a dev box at a load average of 800 to 1,100 on 288 processors, a 10 s wait for a
// terminal line failed 2 runs of the prompt job family in 25, and one of those tests took 270 s;
// a minute counted from the gaps between polls failed too, when the test process ran and the
// process it waited for was starved.
//
// 30 s is the time a wait that gave up leaves for what must still run before go test's alarm panics
// the binary: the failing test's cleanups (a kill of what it started, and the wait for it), each
// later wait of the test, which then fails at once, and the test's report. The alarm prints no
// running test's log, and without -v a failed subtest's text is printed only once its parent test
// ends, so a margin those steps outlast loses the text that names the wait. It is testwait's.
const waitMargin = testwait.Margin

// waitsGaveUp reports whether the moment every wait for a fact in these tests gives up has passed
// (testwait.UntilGiveUp). Under -timeout 0 it never has. The prompt job helper has the deadline
// helperTimeout gives it, so its waits give up before the test's. When it has passed, it notes so
// on stderr (testwait.NoteGaveUp) before the caller fails the test with its own text.
func waitsGaveUp(t *testing.T) bool {
	if testwait.UntilGiveUp(t) > 0 {
		return false
	}
	testwait.NoteGaveUp(t)
	return true
}

// commandLateSlack is testwait.LateSlack for a command in another process (an agent-secrets binary
// the test runs, a helper subprocess): it also starts a process, ends it and drains its pipes, and
// the meter counts only the time this process was held up, not the time the machine starved that
// one.
const commandLateSlack = 5 * time.Second

// endsByItsDeadline is testwait.EndsByItsDeadline under this package's own name, for the reason
// onTimeWithin is: serialscan's -bound flag names both.
func endsByItsDeadline[T any](t *testing.T, meter *testwait.StallMeter, what string, start time.Time, deadline time.Duration, ch <-chan T) T {
	t.Helper()
	return testwait.EndsByItsDeadline(t, meter, what, start, deadline, ch)
}

// requireOnTime is onTimeWithin for code in this process (testwait.LateSlack).
func requireOnTime(t *testing.T, meter *testwait.StallMeter, what string, start time.Time, deadline time.Duration) time.Duration {
	t.Helper()
	return onTimeWithin(t, meter, what, start, deadline, testwait.LateSlack)
}

// requireCommandOnTime is onTimeWithin for a command in another process (commandLateSlack).
func requireCommandOnTime(t *testing.T, meter *testwait.StallMeter, what string, start time.Time, deadline time.Duration) time.Duration {
	t.Helper()
	return onTimeWithin(t, meter, what, start, deadline, commandLateSlack)
}

// onTimeWithin is testwait.OnTimeWithin under this package's own name: serialscan, which writes
// each test's "Not parallel" line, reads a test as holding code to a wall-clock bound only where it
// calls a function of this package that its -bound flag names, and that flag names this one and
// endsByItsDeadline (-bound onTimeWithin,endsByItsDeadline), so a test that times code against a
// deadline stays serial.
func onTimeWithin(t *testing.T, meter *testwait.StallMeter, what string, start time.Time, deadline, slack time.Duration) time.Duration {
	t.Helper()
	return testwait.OnTimeWithin(t, meter, what, start, deadline, slack)
}
