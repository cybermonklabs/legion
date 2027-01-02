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

const marginCeiling = 30 * time.Second

var marginFlag = flag.Duration("testwait.margin", 0, "how long before the test binary's deadline a wait gives up, at most a quarter of -test.timeout, in place of testwait.Margin's 30 s")

// Margin is what a wait leaves its test before the test binary's deadline to fail in and run its
// cleanups: 30 s (or -testwait.margin, where above 0), or a quarter of the binary's -test.timeout
// where that is less, so a short binary keeps most of its time for its waits.
func Margin() time.Duration {
	ceiling := marginCeiling
	if *marginFlag > 0 {
		ceiling = *marginFlag
	}
	if span, bounded := timeoutFlag(); bounded && span/4 < ceiling {
		return span / 4
	}
	return ceiling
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
	margin := Margin()
	limit, limited := giveUpAt(t, margin)
	end := endOf(t, "Context", spans, began, limit, limited)
	shared.Watch(t, shared.Bound{Function: "Context", Began: began, End: end.at, EndDescription: end.description(margin), Caller: packagePrefix})
	ctx, cancel := context.WithDeadline(context.WithValue(context.Background(), contextEndKey{}, contextEnd{end, margin}), end.at)
	t.Cleanup(cancel)
	return ctx
}

type contextEndKey struct{}

type contextEnd struct {
	waitEnd
	margin time.Duration
}

// AtDeadline reports whether a Context ends at its test binary's deadline less Margin, rather than
// at the end of its own span, and that Margin. It is false for a context whose deadline is not the
// one Context gave it, such as a shorter timeout derived from it.
func AtDeadline(ctx context.Context) (margin time.Duration, atDeadline bool) {
	end, made := ctx.Value(contextEndKey{}).(contextEnd)
	deadline, bounded := ctx.Deadline()
	return end.margin, made && !end.bySpan && bounded && deadline.Equal(end.at)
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
	timingBegan := time.Now()
	if waitUntil(time.Now().Add(bound), poll, condition) {
		t.Logf("TIMING %s took %.2fs WithinPolling %s", time.Now().Format("15:04:05.000"), time.Since(timingBegan).Seconds(), what)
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
	margin := Margin()
	limit, limited := giveUpAt(t, margin)
	end := endOf(t, function, spans, began, limit, limited)
	value, ended, ok := receive(end.at, ch)
	if ok {
		return value
	}
	gaveUp := fmt.Sprintf("testwait: %s: gave up waiting for %s after %s at %s, ",
		t.Name(), what, ended.Sub(began).Round(time.Millisecond), ended.UTC().Format(time.RFC3339Nano))
	if end.bySpan {
		gaveUp += "the end of its span of " + end.span.String()
	} else {
		timeout, _ := timeoutFlag()
		gaveUp += fmt.Sprintf("%s before the test binary's deadline %s (-test.timeout %s)",
			margin, limit.Add(margin).UTC().Format(time.RFC3339Nano), timeout)
	}
	text := oneLine.Replace(gaveUp)
	_, _ = os.Stderr.WriteString(text + "\n")
	shared.Fail(t, text, shared.Wait{What: what, Began: began, End: end.at, GaveUp: ended, EndDescription: end.description(margin)})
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

func timeoutFlag() (time.Duration, bool) {
	timeout := flag.Lookup("test.timeout")
	if timeout == nil {
		return 0, false
	}
	getter, ok := timeout.Value.(flag.Getter)
	if !ok {
		return 0, false
	}
	span, ok := getter.Get().(time.Duration)
	if !ok || span <= 0 {
		return 0, false
	}
	return span, true
}

func poll(t testing.TB, function, what string, holds func() bool, reading func() string, spans []Span) {
	t.Helper()
	began := time.Now()
	margin := Margin()
	limit, limited := giveUpAt(t, margin)
	end := endOf(t, function, spans, began, limit, limited)
	if !asked(end.at, holds) {
		gaveUp(t, what, began, end, margin, reading)
	}
	t.Logf("TIMING %s took %.2fs %s %s", time.Now().Format("15:04:05.000"), time.Since(began).Seconds(), function, what)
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

func giveUpAt(t testing.TB, margin time.Duration) (time.Time, bool) {
	var deadline time.Time
	var bounded bool
	if named, ok := t.(interface{ Deadline() (time.Time, bool) }); ok {
		deadline, bounded = named.Deadline()
	} else {
		deadline, bounded = flagDeadline()
	}
	if !bounded {
		return time.Time{}, false
	}
	return deadline.Add(-margin), true
}

func flagDeadline() (time.Time, bool) {
	if at, set := shared.AlarmDeadline(); set {
		return at, true
	}
	span, bounded := timeoutFlag()
	if !bounded {
		return time.Time{}, false
	}
	return started.Add(span), true
}

var oneLine = strings.NewReplacer("\n", `\n`, "\r", `\r`)

func announce(name, what string, end waitEnd, margin time.Duration, reading func() string) string {
	ended := fmt.Sprintf("%s before the test binary's deadline", margin)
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

func gaveUp(t testing.TB, what string, began time.Time, end waitEnd, margin time.Duration, reading func() string) {
	t.Helper()
	text := announce(t.Name(), what, end, margin, reading)
	shared.Fail(t, text, shared.Wait{What: what, Began: began, End: end.at, GaveUp: time.Now(), EndDescription: end.description(margin)})
}
