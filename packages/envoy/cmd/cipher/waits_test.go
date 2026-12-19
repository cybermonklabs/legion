// packages/envoy/cmd/cipher/waits_test.go
//
// The waits this package's tests share. A test waits for a fact it expects: a line on a terminal,
// a process's end, a file, a request a fake saw. Such a wait has one bound, the moment every such
// wait gives up (waitsGaveUp, stallwait.UntilGiveUp), and no span of its own. A row whose claim is
// that code in this process honours a deadline of its own, or waits for nothing, times that code
// against its deadline instead, allowing for the time this process was held up meanwhile
// (requireOnTime, endsByItsDeadline, over stallwait.StallMeter).
package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/testwait/stallwait"
)

// waitMargin is how long before the test binary's deadline (go test's -timeout) every wait for a
// fact in these tests gives up, and that moment is the one bound they have (waitsGaveUp). A fact
// that comes ends its wait at once. A fact that never comes fails the test at that moment, with
// the wait's own text, which says what it waited for.
//
// No wait has a span of its own: that would measure how fast the machine runs the process being
// waited for, not whether the expected fact comes.
//
// 30 s is the time a wait that gave up leaves for what must still run before go test's alarm panics
// the binary: the failing test's cleanups (a kill of what it started, and the wait for it), each
// later wait of the test, which then fails at once, and the test's report. The alarm prints no
// running test's log, and without -v a failed subtest's text is printed only once its parent test
// ends, so a margin those steps outlast loses the text that names the wait. It is testwait's.
const waitMargin = testwait.Margin

// waitsGaveUp reports whether the moment every wait for a fact in these tests gives up has passed
// (stallwait.UntilGiveUp). Under -timeout 0 it never has. The prompt job helper has the deadline
// helperTimeout gives it, so its waits give up before the test's. When it has passed, it notes so
// on stderr (stallwait.NoteGaveUp) before the caller fails the test with its own text.
func waitsGaveUp(t *testing.T) bool {
	if stallwait.UntilGiveUp(t) > 0 {
		return false
	}
	stallwait.NoteGaveUp(t)
	return true
}

// endsByItsDeadline waits for in-process code and checks its own deadline, through
// stallwait.EndsByItsDeadline.
func endsByItsDeadline[T any](t *testing.T, meter *stallwait.StallMeter, what string, start time.Time, deadline time.Duration, ch <-chan T) T {
	t.Helper()
	return stallwait.EndsByItsDeadline(t, meter, what, start, deadline, ch)
}

// requireOnTime is onTimeWithin for code in this process (stallwait.LateSlack).
//
// A command in another process is not timed this way: the machine can starve it without holding
// this process up, which the meter cannot count.
func requireOnTime(t *testing.T, meter *stallwait.StallMeter, what string, start time.Time, deadline time.Duration) time.Duration {
	t.Helper()
	return onTimeWithin(t, meter, what, start, deadline, stallwait.LateSlack)
}

// onTimeWithin checks an in-process operation's deadline through stallwait.OnTimeWithin.
func onTimeWithin(t *testing.T, meter *stallwait.StallMeter, what string, start time.Time, deadline, slack time.Duration) time.Duration {
	t.Helper()
	return stallwait.OnTimeWithin(t, meter, what, start, deadline, slack)
}
