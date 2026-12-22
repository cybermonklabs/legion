// Package testwait holds the bounded wait the daemon's tests share. A test that drives real
// processes, a real database or a real socket waits for something it cannot make happen on its
// own — a delivery, the transaction that answers it — and asks for it until it comes or the wait
// ends, failing by name. Eventually is the wait a test usually wants, and Until is Eventually for
// a condition that can say what it read; Context gives a call that takes a context the same
// bound, Remaining gives it as a duration, Receive waits for one receive from a channel, and
// Returns waits for a call that takes no context, such as a Wait, to return.
// WithinPolling takes a bound and a pace of its own; Holds answers rather than fails, for a caller
// whose failure text is its own; Bounded is the clamp alone, for a wait that holds the rest
// itself; and ReceiveWithin is a receive whose bound is the thing under test.
//
// Eventually, Until, Context, Remaining, Receive and Returns each end at the end of their span or
// at the test binary's deadline less their margin, whichever comes first. The span runs from the
// moment the wait begins and is DefaultSpan, 5 minutes: a step that a loaded machine makes slow
// still passes, and a fact that never comes fails its test within the span rather than holding the
// run until its deadline. A call whose fact takes longer gives its wait a longer span of its own as
// its last argument, testwait.Span(d). A call gives at most one, and one not longer than
// DefaultSpan fails the test at once: a shorter bound is Bounded's or WithinPolling's. The margin
// is Margin, 30 s, for all but Receive and Returns, whose margin is the smaller of Margin and a
// quarter of the -timeout (marginOf). Under -timeout 0 the binary has no deadline, and the span
// alone ends a wait.
//
// A wait of Eventually or Until that its span ended writes "testwait: <test>: gave up waiting for
// <what> after its span of <span>; last read: <reading>" to stderr at once, then fails the test
// with the same text; one that the deadline ended writes, and fails with, "testwait: <test>: gave
// up waiting for <what> 30s before the test binary's deadline; last read: <reading>". "last read"
// is there only for Until; Receive's texts, which Returns shares, are in Receive's comment. The
// direct write is there because Go's alarm panics without printing a running test's log, so a
// cleanup that outlasted the margin would otherwise take the message with it. The text is one
// line: a newline in what or in the reading is written as \n. The reading prints as %+v prints it
// at its top level; below the top it reads a basic value or calls a Format, Error or String method
// behind a pointer of an exported field, which prints <nil> where it is nil and its address
// otherwise, and it reads nothing behind an unexported field, an anonymous embedding of an
// unexported type among them, or behind any value below one, that embedding's exported fields
// included (it calls no method of such a value and follows no pointer it holds, which prints as
// its address), and no struct, slice or map behind any pointer below the top (shared.Describe). A
// reading that holds such an exported pointer to a value a goroutine still writes must be a
// snapshot its caller takes, copied under that value's lock. After the failure of an Eventually,
// Until, Receive or Returns that gives up, the test's output carries the goroutine stacks as the
// wait gave up, the dump Go's alarm would print had the wait not given up before it: the waiting
// goroutine's, then those its test started, those whose creator is no longer running and the test
// binary's own, up to a bound; the goroutines other running tests started are counted, not printed
// (shared.Fail). WithinPolling and ReceiveWithin fail with their own text and print none. A wait
// with a failure text of its own that takes its bound from Remaining or Context gets the same
// stacks: the watch's cleanup reads and prints them when the test has failed after that bound ended
// by the time that cleanup runs, however long after the bound's end (shared.Watch). Cleanups run
// last in, first out, and Go's testing has no hook that runs after every cleanup, so a failure that
// a cleanup makes after the watch's cleanup has run gets no dump of the bounds taken before it. A
// watcher first made after its test's body ended keeps no bound that Bounded hands back unclamped,
// but still watches every other.
//
// Waits that hold their spans one after another, or the run itself, can bring the test binary to
// its deadline less the margin. A wait that begins after that moment, its own end, asks once and
// fails. Its failure says it is collateral, how long it waited, how far after that caller's end it
// began, and names the longest completed testwait wait recorded so far. Where no give-up of the
// binary has printed the goroutine stacks yet, they follow that line. Under a -timeout of 30 s or
// less every Eventually, Until, Context and Remaining begins after its end; Receive's margin is then
// a quarter of the -timeout (marginOf), so it still waits, and Bounded's span is the caller's.
package testwait

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	shared "github.com/sjawhar/envoy/testwait"
)

// Poll is pace, the package's own, for a caller that asks a condition in a loop of its own. One
// value, so the package's waits and those loops cannot come to ask at two paces.
const Poll = pace

// Margin is how long before the test binary's deadline Eventually, Until, Context and Remaining
// end at the latest: the time the failing test's cleanups and the failure itself have to run in
// before Go's alarm panics the binary.
const Margin = 30 * time.Second

// DefaultSpan is how long Eventually, Until, Context, Remaining, Receive and Returns wait from the
// moment they begin, where the call gives no Span and the test binary's deadline less the wait's
// margin does not come first.
const DefaultSpan = 5 * time.Minute

// Span is the span one call of Eventually, Until, Context, Remaining, Receive or Returns gives its
// wait in place of DefaultSpan, for a fact that takes longer. It must be longer than DefaultSpan,
// and the wait still ends at the test binary's deadline less its margin where that comes first.
type Span time.Duration

// defaultSpan is the span of a wait whose call gives none. It is DefaultSpan, except in a child
// run of this package's own tests, which sets it shorter before its one wait.
var defaultSpan = DefaultSpan

// pace is how often a condition is asked. It is short enough that a test which passes in
// milliseconds still does, and long enough that a waiting test costs a loaded machine little.
const pace = 10 * time.Millisecond

// started is when this process began, for a testing.TB that cannot name its deadline: testing
// arms its alarm at the -timeout flag's span from a moment later than this one, so the deadline
// read from here is a little early and never late.
var started = time.Now()

// Eventually waits until holds reports true. It ends at the end of its span (DefaultSpan, or the
// call's Span) or at the test binary's deadline less Margin, whichever comes first, and then fails
// t naming what.
func Eventually(t testing.TB, what string, holds func() bool, spans ...Span) {
	t.Helper()
	poll(t, "Eventually", what, holds, nil, spans)
}

// Until waits as Eventually does until read reports true, and returns what it read then. The
// failure prints the last value read.
func Until[T any](t testing.TB, what string, read func() (T, bool), spans ...Span) T {
	t.Helper()
	var value T
	poll(t, "Until", what, func() bool {
		var holds bool
		value, holds = read()
		return holds
	}, func() string { return shared.Describe(value) }, spans)
	return value
}

// Context gives a context, cancelled when t ends, whose deadline is the end of its span
// (DefaultSpan, or the call's Span) from this call, or the test binary's deadline less Margin where
// that comes first; under -timeout 0, the end of its span. Its deadline is watched (shared.Watch):
// where a test fails after a call under it ended there, the watch's cleanup reads and prints the
// goroutine stacks, however long after the deadline that cleanup runs.
func Context(t testing.TB, spans ...Span) context.Context {
	t.Helper()
	began := time.Now()
	limit, limited := giveUpAt(t)
	end := endOf(t, "Context", spans, began, limit, limited)
	shared.Watch(t, shared.Bound{Function: "Context", Began: began, End: end.at, EndDescription: end.description(Margin), Caller: packagePrefix})
	ctx, cancel := context.WithDeadline(context.Background(), end.at)
	t.Cleanup(cancel)
	return ctx
}

// Bounded is bound, or what is left of the test binary's own deadline less spare when that is
// sooner, so a -timeout smaller than bound still reports the wait rather than the binary's panic.
// It is for a wait whose bound or spare is its own: a bound shorter than DefaultSpan, or a spare
// other than the package's margin, which Eventually, Until, Context, Remaining, Receive and Returns
// always leave. The bound it gives is watched (shared.Watch).
func Bounded(t *testing.T, bound, spare time.Duration) time.Duration {
	if testDeadline, ok := t.Deadline(); ok {
		if left := time.Until(testDeadline) - spare; left < bound {
			shared.Watch(t, shared.Bound{Function: "Bounded", End: testDeadline.Add(-spare), EndDescription: shared.DeadlineLess(spare), Caller: packagePrefix})
			return left
		}
	}
	now := time.Now()
	shared.Watch(t, shared.Bound{Function: "Bounded", Began: now, End: now.Add(bound), Span: true, EndDescription: ownSpan(bound), Caller: packagePrefix})
	return bound
}

// ownSpan is the EndDescription of a wait or a bound that its own span ends.
func ownSpan(span time.Duration) string {
	return "the wait's own span of " + span.String()
}

// WithinPolling waits for condition under the caller's own bound and its own pace, with no
// clamp to the test binary's deadline, failing the test with what it waited for when the bound
// passes: a wait whose span is the thing under test says how long it means to wait.
func WithinPolling(t *testing.T, bound, poll time.Duration, what string, condition func() bool) {
	t.Helper()
	if waitUntil(time.Now().Add(bound), poll, condition) {
		return
	}
	t.Fatalf("timed out waiting for %s", what)
}

// Holds reports whether condition held before bound passed, and fails nothing itself: a caller
// that keeps a failure text of its own, prints what it read when it gave up, or carries on
// either way takes the answer rather than the test. The caller gives the pace as well, because
// a question that costs something — a database read, a walk of /proc — or that is itself an
// attempt must not be asked a hundred times a second; Poll is this package's own.
func Holds(bound, poll time.Duration, condition func() bool) bool {
	return waitUntil(time.Now().Add(bound), poll, condition)
}

// waitUntil asks condition every poll until it holds or deadline passes, reporting which. It
// asks once more after the deadline, so a condition that came true during the last sleep is not
// reported false: the alternative loses a race against the thing it waits for, and the cost is
// one more question on the path where the wait has already failed.
func waitUntil(deadline time.Time, poll time.Duration, condition func() bool) bool {
	for time.Now().Before(deadline) {
		if condition() {
			return true
		}
		time.Sleep(poll)
	}
	return condition()
}

// marginCap is the most Receive gives up before the test binary's deadline: margin, the time the
// failing test's cleanups have to stop what it ran (a launcher, its connections) before Go's alarm
// panics the binary. Under a -test.timeout shorter than marginShare times marginCap, the margin is
// that timeout divided by marginShare instead, so a wait under a -timeout of 30 s or less still
// waits (a quarter of a 25 s -timeout is 6.25 s, and its waits give up 18.75 s after the binary
// began).
const (
	marginCap   = Margin
	marginShare = 4
)

// marginOf is the margin of a test binary whose -test.timeout is timeout.
func marginOf(timeout time.Duration) time.Duration {
	return min(marginCap, timeout/marginShare)
}

// Receive waits for one receive from ch (a value, or the close of ch, which gives the zero
// value) and returns it. It ends at the end of its span (DefaultSpan, or the call's Span) or at the
// test binary's deadline, the one go test's -timeout sets, less its margin (marginOf the
// -timeout), whichever comes first; under -timeout 0, at the end of its span. A row whose verdict
// is what a call answers waits for that answer here, so a call that waits for ever fails by name
// and a call that a loaded machine makes slow passes. A wait that its span ended writes
// "testwait: <test>: gave up waiting for <what> after <waited> at <when>, the end of its span of
// <span>", and one that the deadline ended writes "testwait: <test>: gave up waiting for <what>
// after <waited> at <when>, <margin> before the test binary's deadline <deadline> (-test.timeout
// <timeout>)", to stderr at once, and then fails the test with the same text: Go's alarm panics
// without printing a running test's log, so a cleanup that outlasted the margin would otherwise
// take the failure with it. The time waited tells a wait that hung from one that began after an
// earlier one had spent the deadline. <when> is the clock's reading as the wait gave up, so a
// reader can hold that it gave up no earlier than its end. The text is one line: a newline in
// what is written as \n.
func Receive[T any](t *testing.T, what string, ch <-chan T, spans ...Span) T {
	t.Helper()
	return receiveOrGiveUp(t, "Receive", what, ch, spans)
}

// Returns runs call on a goroutine of its own and waits for it to return as Receive waits for a
// receive: for a call that takes no context and gives no channel to wait on, such as a
// supervise.Machine's Wait or a sync.WaitGroup's Wait. It ends at the end of its span
// (DefaultSpan, or the call's Span) or at the test binary's deadline less Receive's margin,
// whichever comes first, and a call that has not returned by then fails t with Receive's text, the
// goroutine stacks after it; that call still runs on its own goroutine after the failure. It calls
// t.FailNow, so it must be called from the goroutine running the test.
func Returns(t *testing.T, what string, call func(), spans ...Span) {
	t.Helper()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		call()
	}()
	receiveOrGiveUp(t, "Returns", what, returned, spans)
}

// receiveOrGiveUp is Receive's wait and give-up, for function, the member of the package t's test
// called, which a refused Span names.
func receiveOrGiveUp[T any](t *testing.T, function, what string, ch <-chan T, spans []Span) T {
	t.Helper()
	began := time.Now()
	deadline, limited := t.Deadline()
	var timeout, receiveMargin time.Duration
	if limited {
		timeout = timeoutFlag()
		receiveMargin = marginOf(timeout)
	}
	end := endOf(t, function, spans, began, deadline.Add(-receiveMargin), limited)
	value, ended, ok := receive(end.at, ch)
	if ok {
		return value
	}
	gaveUp := fmt.Sprintf("testwait: %s: gave up waiting for %s after %s at %s, ",
		t.Name(), what, ended.Sub(began).Round(time.Millisecond), ended.UTC().Format(time.RFC3339Nano))
	if end.bySpan {
		gaveUp += "the end of its span of " + end.span.String()
	} else {
		gaveUp += fmt.Sprintf("%s before the test binary's deadline %s (-test.timeout %s)",
			receiveMargin, deadline.UTC().Format(time.RFC3339Nano), timeout)
	}
	text := oneLine.Replace(gaveUp)
	_, _ = os.Stderr.WriteString(text + "\n")
	shared.Fail(t, text, shared.Wait{What: what, Began: began, End: end.at, GaveUp: ended, EndDescription: end.description(receiveMargin)})
	return value
}

// receive waits for one receive from ch until end. It returns the value and true, or the zero
// value, false and the wall clock's reading at the moment it gave up.
func receive[T any](end time.Time, ch <-chan T) (T, time.Time, bool) {
	expired := time.After(time.Until(end))
	select {
	case value := <-ch:
		return value, time.Time{}, true
	case <-expired:
	}
	// end has passed: a value that came beside the timer is still taken.
	select {
	case value := <-ch:
		return value, time.Time{}, true
	default:
	}
	var zero T
	return zero, time.Now(), false
}

// ReceiveWithin is one receive from ch (a value, or the close of ch, which gives the zero value)
// within bound of real time, for a wait whose span is the thing under test, as WithinPolling is
// for a condition: an answer that comes late is the failure, so the bound is the caller's alone,
// with no clamp to the test binary's deadline. A receive that has not come by then fails the test
// with "<what> did not come within <bound>: <why>", why being the caller's reading of the late
// answer, what the wait proves the call does not do.
func ReceiveWithin[T any](t *testing.T, bound time.Duration, what, why string, ch <-chan T) T {
	t.Helper()
	timer := time.NewTimer(bound)
	defer timer.Stop()
	select {
	case value := <-ch:
		return value
	case <-timer.C:
	}
	t.Fatalf("%s did not come within %s: %s", what, bound, why)
	var zero T
	return zero
}

// timeoutFlag is the test binary's -test.timeout, as testing registers it (a time.Duration flag).
// Its caller, Receive, reads it only once t.Deadline has reported a deadline, which only that flag
// sets. BinaryDeadline reads that flag too, for a TestMain, and adds it to the moment it is called.
func timeoutFlag() time.Duration {
	return flag.Lookup("test.timeout").Value.(flag.Getter).Get().(time.Duration)
}

// poll asks holds at the package's pace until it reports true. Once the wait's end (endOf) has
// passed and holds still reports false, gaveUp fails t, with reading's text when the wait has one.
// function is the member of the package t's test called, which a refused Span names. A wait that
// begins with the test binary's deadline less Margin already passed (spent) asks once, and the
// line printed after its failure says it is collateral (shared.Fail): the deadline was spent before
// this wait began, by earlier waits or by the run itself.
func poll(t testing.TB, function, what string, holds func() bool, reading func() string, spans []Span) {
	t.Helper()
	began := time.Now()
	limit, limited := giveUpAt(t)
	end := endOf(t, function, spans, began, limit, limited)
	if !asked(end.at, holds) {
		gaveUp(t, what, began, end, reading)
	}
}

// asked asks holds at the package's pace until it reports true, and reports whether it did. Once
// end has passed a false answer ends the asking, so the question is asked once after end.
func asked(end time.Time, holds func() bool) bool {
	for !holds() {
		if !time.Now().Before(end) {
			return false
		}
		<-time.After(pace)
	}
	return true
}

// waitEnd is the moment a wait ends, and what ends it there: its own span, or the test binary's
// deadline less the wait's margin.
type waitEnd struct {
	at     time.Time
	span   time.Duration
	bySpan bool
}

// endOf is the end of a wait that function begins at began: began plus its span, or limit, the
// test binary's deadline less the wait's margin, where limit comes no later. limited false says the
// binary has no deadline (-timeout 0), so the span alone ends the wait. The span is defaultSpan,
// or the one Span spans holds; spans of more than one Span, or a Span not longer than defaultSpan,
// fail t at once, naming function and what spans holds.
func endOf(t testing.TB, function string, spans []Span, began, limit time.Time, limited bool) waitEnd {
	t.Helper()
	span := defaultSpan
	switch {
	case len(spans) > 1:
		given := make([]string, len(spans))
		for i, s := range spans {
			given[i] = time.Duration(s).String()
		}
		t.Fatalf("testwait.%s: a call gives at most one Span, and this one gave %d: %s", function, len(spans), strings.Join(given, ", "))
	case len(spans) == 1 && time.Duration(spans[0]) <= defaultSpan:
		t.Fatalf("testwait.%s: Span %s is not longer than the default span %s; a shorter bound is Bounded's or WithinPolling's", function, time.Duration(spans[0]), defaultSpan)
	case len(spans) == 1:
		span = time.Duration(spans[0])
	}
	if bySpan := began.Add(span); !limited || bySpan.Before(limit) {
		return waitEnd{at: bySpan, span: span, bySpan: true}
	}
	return waitEnd{at: limit, span: span}
}

// description is what ends the wait at e, as a Wait's or a Bound's EndDescription reads it: its
// own span, or the test binary's deadline less margin.
func (e waitEnd) description(margin time.Duration) string {
	if e.bySpan {
		return ownSpan(e.span)
	}
	return shared.DeadlineLess(margin)
}

// giveUpAt is the test binary's deadline less Margin, the latest moment a wait in t ends, and false
// when the binary has no deadline (-timeout 0). A *testing.T, or any testing.TB with a Deadline
// method, names the deadline; for another (a benchmark) it is the -timeout flag's span from the
// process's start, which is how testing arms its own alarm.
func giveUpAt(t testing.TB) (time.Time, bool) {
	if named, ok := t.(interface{ Deadline() (time.Time, bool) }); ok {
		return lessMargin(named.Deadline())
	}
	return lessMargin(flagDeadline())
}

// lessMargin is deadline less margin, and false when there is no deadline.
func lessMargin(deadline time.Time, bounded bool) (time.Time, bool) {
	if !bounded {
		return time.Time{}, false
	}
	return deadline.Add(-Margin), true
}

// flagDeadline is when go test's alarm rings as Run recorded it (shared.AlarmDeadline), once the
// TestMain has run its tests through Run; before that, or in a binary whose TestMain does not, the
// -timeout flag's span from the process's start. It is false when the flag is absent or 0.
func flagDeadline() (time.Time, bool) {
	if at, set := shared.AlarmDeadline(); set {
		return at, true
	}
	timeout := flag.Lookup("test.timeout")
	if timeout == nil {
		return time.Time{}, false
	}
	getter, ok := timeout.Value.(flag.Getter)
	if !ok {
		return time.Time{}, false
	}
	span, ok := getter.Get().(time.Duration)
	if !ok || span <= 0 {
		return time.Time{}, false
	}
	return started.Add(span), true
}

// oneLine writes a newline or a carriage return as its escape, so a failure text is one line.
var oneLine = strings.NewReplacer("\n", `\n`, "\r", `\r`)

// announce is the text of a wait that end ended, in the test named name: it writes the text to
// stderr at once and returns it. reading is the wait's last reading, or nil for a wait that has
// none.
func announce(name, what string, end waitEnd, reading func() string) string {
	ended := fmt.Sprintf("%s before the test binary's deadline", Margin)
	if end.bySpan {
		ended = "after its span of " + end.span.String()
	}
	text := fmt.Sprintf("testwait: %s: gave up waiting for %s %s", name, what, ended)
	if reading != nil {
		text += "; last read: " + reading()
	}
	text = oneLine.Replace(text)
	_, _ = os.Stderr.WriteString(text + "\n")
	return text
}

// gaveUp ends a wait in t that end ended: it writes the failure's text at once, then fails t with
// it through the shared tail (shared.Fail), which, once t has failed, prints the wait's diagnostics
// after that line. began is when the wait began on the wall clock, and the wait is spent where end
// had passed by then. The diagnostics take the moment it gave up from the wall clock too, now, so
// the spans they print are that clock's.
func gaveUp(t testing.TB, what string, began time.Time, end waitEnd, reading func() string) {
	t.Helper()
	text := announce(t.Name(), what, end, reading)
	shared.Fail(t, text, shared.Wait{What: what, Began: began, End: end.at, GaveUp: time.Now(), EndDescription: end.description(Margin)})
}
