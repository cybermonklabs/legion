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

const Poll = pace

const Margin = 30 * time.Second

// marginFlag, when set, replaces Margin in this binary's waits. A test that runs its own binary as
// a child process already gives the child a -test.timeout short of its own deadline, and keeps its
// cleanup room there; it passes the child only what the child's own cleanup needs.
var marginFlag = flag.Duration("testwait.margin", 0, "how long before the test binary's deadline a wait gives up, in place of testwait.Margin")

func margin() time.Duration {
	if *marginFlag > 0 {
		return *marginFlag
	}
	return Margin
}

const DefaultSpan = 5 * time.Minute

type Span time.Duration

var defaultSpan = DefaultSpan

const pace = 10 * time.Millisecond

var started = time.Now()

func Eventually(t testing.TB, what string, holds func() bool, spans ...Span) {
	t.Helper()
	poll(t, "Eventually", what, holds, nil, spans)
}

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

func Context(t testing.TB, spans ...Span) context.Context {
	t.Helper()
	began := time.Now()
	limit, limited := giveUpAt(t)
	end := endOf(t, "Context", spans, began, limit, limited)
	shared.Watch(t, shared.Bound{Function: "Context", Began: began, End: end.at, EndDescription: end.description(margin()), Caller: packagePrefix})
	ctx, cancel := context.WithDeadline(context.Background(), end.at)
	t.Cleanup(cancel)
	return ctx
}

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

func ownSpan(span time.Duration) string {
	return "the wait's own span of " + span.String()
}

func WithinPolling(t *testing.T, bound, poll time.Duration, what string, condition func() bool) {
	t.Helper()
	if waitUntil(time.Now().Add(bound), poll, condition) {
		return
	}
	t.Fatalf("timed out waiting for %s", what)
}

func Holds(bound, poll time.Duration, condition func() bool) bool {
	return waitUntil(time.Now().Add(bound), poll, condition)
}

func waitUntil(deadline time.Time, poll time.Duration, condition func() bool) bool {
	for time.Now().Before(deadline) {
		if condition() {
			return true
		}
		time.Sleep(poll)
	}
	return condition()
}

const marginShare = 4

func marginOf(timeout time.Duration) time.Duration {
	return min(margin(), timeout/marginShare)
}

func Receive[T any](t *testing.T, what string, ch <-chan T, spans ...Span) T {
	t.Helper()
	return receiveOrGiveUp(t, "Receive", what, ch, spans)
}

func Returns(t *testing.T, what string, call func(), spans ...Span) {
	t.Helper()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		call()
	}()
	receiveOrGiveUp(t, "Returns", what, returned, spans)
}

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

func receive[T any](end time.Time, ch <-chan T) (T, time.Time, bool) {
	expired := time.After(time.Until(end))
	select {
	case value := <-ch:
		return value, time.Time{}, true
	case <-expired:
	}
	select {
	case value := <-ch:
		return value, time.Time{}, true
	default:
	}
	var zero T
	return zero, time.Now(), false
}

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

func timeoutFlag() time.Duration {
	return flag.Lookup("test.timeout").Value.(flag.Getter).Get().(time.Duration)
}

func poll(t testing.TB, function, what string, holds func() bool, reading func() string, spans []Span) {
	t.Helper()
	began := time.Now()
	limit, limited := giveUpAt(t)
	end := endOf(t, function, spans, began, limit, limited)
	if !asked(end.at, holds) {
		gaveUp(t, what, began, end, reading)
	}
}

func asked(end time.Time, holds func() bool) bool {
	for !holds() {
		if !time.Now().Before(end) {
			return false
		}
		<-time.After(pace)
	}
	return true
}

type waitEnd struct {
	at     time.Time
	span   time.Duration
	bySpan bool
}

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

func (e waitEnd) description(margin time.Duration) string {
	if e.bySpan {
		return ownSpan(e.span)
	}
	return shared.DeadlineLess(margin)
}

func giveUpAt(t testing.TB) (time.Time, bool) {
	if named, ok := t.(interface{ Deadline() (time.Time, bool) }); ok {
		return lessMargin(named.Deadline())
	}
	return lessMargin(flagDeadline())
}

func lessMargin(deadline time.Time, bounded bool) (time.Time, bool) {
	if !bounded {
		return time.Time{}, false
	}
	return deadline.Add(-margin()), true
}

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

var oneLine = strings.NewReplacer("\n", `\n`, "\r", `\r`)

func announce(name, what string, end waitEnd, reading func() string) string {
	ended := fmt.Sprintf("%s before the test binary's deadline", margin())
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

func gaveUp(t testing.TB, what string, began time.Time, end waitEnd, reading func() string) {
	t.Helper()
	text := announce(t.Name(), what, end, reading)
	shared.Fail(t, text, shared.Wait{What: what, Began: began, End: end.at, GaveUp: time.Now(), EndDescription: end.description(margin())})
}
