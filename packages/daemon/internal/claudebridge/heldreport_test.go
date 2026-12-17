package claudebridge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// heldWire is one request as the stand-in Dispatch received it.
type heldWire struct{ method, path, query, body string }

type heldLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *heldLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *heldLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// heldDispatch is a stand-in Dispatch that records every request before handle answers it.
func heldDispatch(t *testing.T, handle func(http.ResponseWriter, *http.Request)) (*httptest.Server, chan heldWire) {
	t.Helper()
	requests := make(chan heldWire, 64)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read %s %s: %v", r.Method, r.URL.Path, err)
		}
		requests <- heldWire{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, string(body)}
		if handle != nil {
			handle(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server, requests
}

func newTestHeldReporter(t *testing.T, server *httptest.Server, logged io.Writer, clock Clock) *heldReports {
	t.Helper()
	reporter := NewHeldReporter(HeldReporterConfig{
		DispatchURL: server.URL + "/", SessionID: "bridge-session", HTTP: server.Client(),
		Log: log.New(logged, "", 0), Clock: clock,
	})
	t.Cleanup(func() { reporter.Close(heldBoundPassed()) })
	reports, ok := reporter.(*heldReports)
	if !ok || reports == nil {
		t.Fatalf("NewHeldReporter made %T for a configuration that names Dispatch, want a reporter that sends", reporter)
	}
	return reports
}

// untilHeldIdle waits until no report and no lookup of r is in flight or queued, so a row can say
// what was never sent.
func untilHeldIdle(t *testing.T, r *heldReports) {
	t.Helper()
	testwait.Eventually(t, "the reporter to have nothing in flight", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.running == 0
	})
}

func requireHeldBody(t *testing.T, wire heldWire, want string) {
	t.Helper()
	if wire.method != http.MethodPost {
		t.Errorf("%s %s, want POST", wire.method, wire.path)
	}
	var got, expected any
	if err := json.Unmarshal([]byte(wire.body), &got); err != nil {
		t.Fatalf("body %q is not JSON: %v", wire.body, err)
	}
	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		t.Fatal(err)
	}
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(expected)
	if !bytes.Equal(gotJSON, wantJSON) {
		t.Errorf("body = %s, want %s", gotJSON, wantJSON)
	}
}

func requireNoRequest(t *testing.T, requests chan heldWire, why string) {
	t.Helper()
	if len(requests) != 0 {
		t.Errorf("%s, but Dispatch received %+v", why, <-requests)
	}
}

const (
	heldClearBody = `{"actor":{"id":"bridge-session","kind":"session"},"held":false}`
	heldSavedBody = `{"actor":{"id":"bridge-session","kind":"session"},"held":true,"reason":"record_unsaved"}`
)

// An attempt's hold goes to its own route as the bridge's session, with its reason; a clear
// sends held false and no reason.
func TestHeldAttemptIsReportedToItsRouteAsTheSession(t *testing.T) {
	t.Parallel()
	server, requests := heldDispatch(t, nil)
	r := newTestHeldReporter(t, server, io.Discard, nil)
	attempt := HeldAttempt{MessageID: "0b6f1c4e-9d1a-4c8e-8f00-5a2b3c4d5e6f", Attempt: 7}
	r.Attempt(attempt, HeldRecordUnsaved)
	held := testwait.Receive(t, "the attempt's hold", requests)
	if held.path != "/api/v2/messages/0b6f1c4e-9d1a-4c8e-8f00-5a2b3c4d5e6f/deliveries/7/held-reports" {
		t.Errorf("hold posted to %s", held.path)
	}
	requireHeldBody(t, held, heldSavedBody)
	untilHeldIdle(t, r)
	r.Attempt(attempt, HeldBehindUndecided)
	requireHeldBody(t, testwait.Receive(t, "the attempt's second reason", requests),
		`{"actor":{"id":"bridge-session","kind":"session"},"held":true,"reason":"behind_undecided"}`)
	untilHeldIdle(t, r)
	r.Attempt(attempt, HeldNone)
	requireHeldBody(t, testwait.Receive(t, "the attempt's clear", requests), heldClearBody)
}

// While one attempt's report waits on Dispatch, every call returns at once, another attempt's
// report goes out beside it, and the waiting attempt's next report is the newest state alone:
// a hold and then a clear never leave the hold last.
func TestHeldAttemptReportsAreSerialAndCoalesceToTheNewestState(t *testing.T) {
	t.Parallel()
	gate := make(chan struct{})
	var opened sync.Once
	open := func() { opened.Do(func() { close(gate) }) }
	t.Cleanup(open)
	var firstOfA atomic.Bool
	server, requests := heldDispatch(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/messages/a/") && firstOfA.CompareAndSwap(false, true) {
			select {
			case <-gate:
			case <-r.Context().Done():
			}
		}
	})
	r := newTestHeldReporter(t, server, io.Discard, nil)
	a := HeldAttempt{MessageID: "a", Attempt: 1}
	r.Attempt(a, HeldRecordUnsaved)
	requireHeldBody(t, testwait.Receive(t, "a's hold, which Dispatch holds", requests), heldSavedBody)
	returned := make(chan struct{})
	go func() {
		for range 1000 {
			r.Attempt(a, HeldBehindUndecided)
		}
		r.Attempt(a, HeldNone)
		r.Attempt(HeldAttempt{MessageID: "b", Attempt: 2}, HeldRecordUnsaved)
		close(returned)
	}()
	testwait.Receive(t, "every call to return while Dispatch holds a's report", returned)
	beside := testwait.Receive(t, "b's hold beside a's held report", requests)
	if beside.path != "/api/v2/messages/b/deliveries/2/held-reports" {
		t.Fatalf("the request beside a's held report is %s %s, want b's hold", beside.method, beside.path)
	}
	open()
	last := testwait.Receive(t, "a's newest state", requests)
	if last.path != "/api/v2/messages/a/deliveries/1/held-reports" {
		t.Fatalf("a's next report went to %s", last.path)
	}
	requireHeldBody(t, last, heldClearBody)
	untilHeldIdle(t, r)
	requireNoRequest(t, requests, "a's 1000 holds were superseded by its clear before they were sent")
}

// The session's count goes to its own route, and coalesces as an attempt's state does.
func TestHeldSessionCountIsSerialAndCoalescesToTheNewestCount(t *testing.T) {
	t.Parallel()
	gate := make(chan struct{})
	var opened sync.Once
	open := func() { opened.Do(func() { close(gate) }) }
	t.Cleanup(open)
	var first atomic.Bool
	server, requests := heldDispatch(t, func(w http.ResponseWriter, r *http.Request) {
		if first.CompareAndSwap(false, true) {
			select {
			case <-gate:
			case <-r.Context().Done():
			}
		}
	})
	r := newTestHeldReporter(t, server, io.Discard, nil)
	r.Session(3, HeldBehindUndecided)
	count := testwait.Receive(t, "the first count", requests)
	if count.path != "/api/v2/agents/bridge-session/held-reports" {
		t.Errorf("count posted to %s", count.path)
	}
	requireHeldBody(t, count, `{"actor":{"id":"bridge-session","kind":"session"},"count":3,"reason":"behind_undecided"}`)
	returned := make(chan struct{})
	go func() {
		for i := range 1000 {
			r.Session(4+i, HeldRecordUnsaved)
		}
		r.Session(0, HeldNone)
		close(returned)
	}()
	testwait.Receive(t, "every count call to return while Dispatch holds the first", returned)
	open()
	requireHeldBody(t, testwait.Receive(t, "the newest count", requests), `{"actor":{"id":"bridge-session","kind":"session"},"count":0}`)
	untilHeldIdle(t, r)
	requireNoRequest(t, requests, "the 1000 counts were superseded before they were sent")
}

// heldClock hands the row each report's bound, which passes only when the row fires it, and, where
// asked is set, the length of each bound first.
type heldClock struct {
	bounds chan chan time.Time
	asked  chan time.Duration
}

func (heldClock) Now() time.Time { return time.Unix(0, 0) }

func (c heldClock) After(d time.Duration) <-chan time.Time {
	if c.asked != nil {
		c.asked <- d
	}
	fires := make(chan time.Time, 1)
	c.bounds <- fires
	return fires
}

// heldTimer is one timer a reporter asked heldTimers for: its length, and the channel it fires on
// once the row fires it.
type heldTimer struct {
	length time.Duration
	fires  chan<- time.Time
}

// heldTimers is a reporter's clock that hands the row each timer the reporter asks for, with its
// length, and fires none of them itself.
type heldTimers chan heldTimer

func (heldTimers) Now() time.Time { return time.Unix(0, 0) }

func (c heldTimers) After(d time.Duration) <-chan time.Time {
	fires := make(chan time.Time, 1)
	c <- heldTimer{length: d, fires: fires}
	return fires
}

// next is the next timer of length the reporter asks for. Looking for another length, it passes
// over each call's bound (heldReportTimeout) unfired: every call asks for one from a goroutine of
// its own, so the bound comes at no fixed place among the other timers.
func (c heldTimers) next(t *testing.T, length time.Duration) heldTimer {
	t.Helper()
	for {
		timer := testwait.Receive(t, fmt.Sprintf("a timer of %s on the reporter's clock", length), (<-chan heldTimer)(c))
		switch timer.length {
		case length:
			return timer
		case heldReportTimeout:
		default:
			t.Fatalf("the reporter asked for a timer of %s, want %s", timer.length, length)
		}
	}
}

// heldBoundPassed is a bound for Close that has passed already: Close gives the session's count
// no time.
func heldBoundPassed() <-chan time.Time {
	passed := make(chan time.Time)
	close(passed)
	return passed
}

// A Dispatch that takes reports and never answers holds no call: each report's call is given up
// at its bound on the bridge's clock, and the report is made again once readBackoff has passed
// for its failures in a row, 1 s and then 2 s. Each kind of failure is logged once, naming the
// bound.
func TestHeldReportsADispatchNeverAnswersAreMadeAgainAndLoggedOnce(t *testing.T) {
	t.Parallel()
	server, requests := heldDispatch(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	timers := make(heldTimers, 64)
	logged := &heldLog{}
	r := newTestHeldReporter(t, server, logged, timers)
	r.Attempt(HeldAttempt{MessageID: "a", Attempt: 1}, HeldRecordUnsaved)
	r.Session(1, HeldRecordUnsaved)
	for round, wait := range []time.Duration{time.Second, 2 * time.Second} {
		routes := map[string]bool{}
		for range 2 {
			routes[testwait.Receive(t, "a report Dispatch holds", requests).path] = true
		}
		if len(routes) != 2 {
			t.Fatalf("round %d sent %v, want the attempt's report and the session's", round, routes)
		}
		var waits []heldTimer
		for len(waits) < 2 {
			switch timer := testwait.Receive(t, "a timer of the reporter's", (<-chan heldTimer)(timers)); timer.length {
			case heldReportTimeout:
				timer.fires <- time.Unix(0, 0)
			case wait:
				waits = append(waits, timer)
			default:
				t.Fatalf("round %d asked for a timer of %s, want a call's bound or the wait of %s before a report is made again", round, timer.length, wait)
			}
		}
		requireNoRequest(t, requests, "a report cut at its bound is made again only once its wait has passed")
		if lines := strings.Count(logged.String(), "\n"); lines != 2 {
			t.Fatalf("after round %d the reporter logged %d lines, want one for each route's timeout:\n%s", round, lines, logged)
		}
		for _, timer := range waits {
			timer.fires <- time.Unix(0, 0)
		}
	}
	testwait.Receive(t, "a report made again a second time", requests)
	for _, want := range []string{"attempt 1 of message a", "held count", heldReportTimeout.String()} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("the log does not say %q:\n%s", want, logged)
		}
	}
}

// A refusal for a cause that can pass (an outage's 503, a 429, or an older Dispatch's 404 for a
// route it lacks or 400 for a reason it does not know yet, which it takes once upgraded) leaves
// the report to be made again on the reporter's clock (readBackoff), 1 s after its first refusal
// in a row and 2 s after its second, until Dispatch takes it, and it is never sent again once it
// has: a hold Dispatch once refused is not lost. A refusal by which the report can never be taken
// is Dispatch's last word on it, and the report may drop: a 403, as for another session's attempt
// or a credential that proves no session, its answer however long, and MESSAGE_NOT_FOUND. Such a
// report is sent once and never again, and no wait is asked for. Each refusal's status and code is
// logged once, and the line says whether the report is sent again.
func TestHeldRefusalsAreMadeAgainUnlessFinalAndLoggedOncePerKind(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		status int
		code   string
		again  bool
	}{
		{name: "an outage", status: http.StatusServiceUnavailable, code: "UNAVAILABLE", again: true},
		{name: "too many requests", status: http.StatusTooManyRequests, code: "RATE_LIMITED", again: true},
		{name: "a route an older Dispatch lacks", status: http.StatusNotFound, code: "NOT_FOUND", again: true},
		{name: "a reason an older Dispatch does not know", status: http.StatusBadRequest, code: "HELD_INPUT", again: true},
		{name: "another session's attempt", status: http.StatusForbidden, code: "HELD_FORBIDDEN"},
		{name: "a credential that proves no session", status: http.StatusForbidden, code: "HELD_NOT_PROVEN"},
		{name: "no such message", status: http.StatusNotFound, code: "MESSAGE_NOT_FOUND"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var refusals atomic.Int32
			refusals.Store(2)
			server, requests := heldDispatch(t, func(w http.ResponseWriter, r *http.Request) {
				if refusals.Add(-1) < 0 {
					return
				}
				why := "refused"
				if row.status == http.StatusForbidden {
					why = strings.Repeat("this session may not report it; ", 1000)
				}
				w.WriteHeader(row.status)
				_, _ = fmt.Fprintf(w, `{"code":%q,"error":%q}`, row.code, why)
			})
			timers, logged := make(heldTimers, 64), &heldLog{}
			r := newTestHeldReporter(t, server, logged, timers)
			a := HeldAttempt{MessageID: "a", Attempt: 1}
			if row.again {
				r.Attempt(a, HeldRecordUnsaved)
				for _, wait := range []time.Duration{time.Second, 2 * time.Second} {
					requireHeldBody(t, testwait.Receive(t, "the hold Dispatch refuses", requests), heldSavedBody)
					again := timers.next(t, wait)
					requireNoRequest(t, requests, "a refused report is made again only once its wait has passed")
					again.fires <- time.Unix(0, 0)
				}
				requireHeldBody(t, testwait.Receive(t, "the hold Dispatch takes", requests), heldSavedBody)
			} else {
				for range 2 {
					r.Attempt(a, HeldRecordUnsaved)
					requireHeldBody(t, testwait.Receive(t, "the hold Dispatch refuses for good", requests), heldSavedBody)
					untilHeldIdle(t, r)
				}
				for len(timers) > 0 {
					if timer := <-timers; timer.length != heldReportTimeout {
						t.Fatalf("the reporter asked for a timer of %s after a refusal for good, want none but each call's bound", timer.length)
					}
				}
			}
			untilHeldIdle(t, r)
			requireNoRequest(t, requests, "a report Dispatch took or refused for good is not sent again")
			text := logged.String()
			if lines := strings.Count(text, "\n"); lines != 1 {
				t.Errorf("logged %d lines, want one for the refusal's status and code:\n%s", lines, text)
			}
			for _, want := range []string{fmt.Sprintf(": %d ", row.status), row.code} {
				if !strings.Contains(text, want) {
					t.Errorf("the log does not say %q:\n%s", want, text)
				}
			}
			if says := strings.Contains(text, "it is sent again"); says != row.again {
				t.Errorf("the log says the report is sent again: %t, want %t:\n%s", says, row.again, text)
			}
		})
	}
}

// A report waiting to be made again gives way to a newer state of its attempt asked for
// meanwhile: the newer state is what goes once the wait has passed, and the stale one is never
// sent again.
func TestHeldReportWaitingToBeMadeAgainGivesWayToANewerState(t *testing.T) {
	t.Parallel()
	var failed atomic.Bool
	server, requests := heldDispatch(t, func(w http.ResponseWriter, r *http.Request) {
		if failed.CompareAndSwap(false, true) {
			w.WriteHeader(http.StatusBadGateway)
		}
	})
	timers := make(heldTimers, 64)
	r := newTestHeldReporter(t, server, io.Discard, timers)
	a := HeldAttempt{MessageID: "a", Attempt: 1}
	r.Attempt(a, HeldRecordUnsaved)
	requireHeldBody(t, testwait.Receive(t, "the hold Dispatch fails", requests), heldSavedBody)
	again := timers.next(t, time.Second)
	r.Attempt(a, HeldNone)
	requireNoRequest(t, requests, "the newer state waits out the wait of the report it replaces")
	again.fires <- time.Unix(0, 0)
	requireHeldBody(t, testwait.Receive(t, "the newer state", requests), heldClearBody)
	untilHeldIdle(t, r)
	requireNoRequest(t, requests, "the hold the clear replaced is never sent again")
}

// Close ends the report in flight, drops what is queued and sends nothing for any later call,
// logging none of it: the bridge closed it on purpose. The report's bound never passes on this
// row's clock, so only Close can end the report Dispatch holds.
func TestHeldCloseEndsTheReportInFlightAndDropsTheQueue(t *testing.T) {
	t.Parallel()
	server, requests := heldDispatch(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	logged := &heldLog{}
	r := newTestHeldReporter(t, server, logged, heldClock{bounds: make(chan chan time.Time, 8)})
	r.Attempt(HeldAttempt{MessageID: "a", Attempt: 1}, HeldRecordUnsaved)
	testwait.Receive(t, "the report Dispatch holds", requests)
	r.Attempt(HeldAttempt{MessageID: "a", Attempt: 1}, HeldNone)
	closed := make(chan struct{})
	go func() {
		r.Close(make(chan time.Time))
		r.Close(make(chan time.Time))
		close(closed)
	}()
	testwait.Receive(t, "Close to end the report Dispatch holds and return", closed)
	r.Attempt(HeldAttempt{MessageID: "b", Attempt: 1}, HeldRecordUnsaved)
	r.Session(1, HeldRecordUnsaved)
	r.Message("c", HeldRecordUnsaved)
	untilHeldIdle(t, r)
	requireNoRequest(t, requests, "a closed reporter sends nothing")
	if logged.String() != "" {
		t.Errorf("Close logged:\n%s", logged)
	}
}

// Close sends the session's count the bridge asked for last, queued behind one in flight, before
// it ends: the bridge reports the count 0 as Claude Code ends, and Close is its last call.
func TestHeldCloseSendsTheSessionsLastCount(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	release := make(chan struct{})
	server, requests := heldDispatch(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			<-release
		}
	})
	r := newTestHeldReporter(t, server, io.Discard, heldClock{bounds: make(chan chan time.Time, 8)})
	r.Session(1, HeldRecordUnsaved)
	testwait.Receive(t, "the count Dispatch holds", requests)
	r.Session(0, HeldNone)
	closed := make(chan struct{})
	go func() {
		r.Close(make(chan time.Time))
		close(closed)
	}()
	close(release)
	testwait.Receive(t, "Close to return", closed)
	select {
	case wire := <-requests:
		requireHeldBody(t, wire, `{"actor":{"id":"bridge-session","kind":"session"},"count":0}`)
	default:
		t.Fatal("Close returned before the session's last count reached Dispatch")
	}
}

// A Dispatch that never answers the session's last count holds Close only until the bound the
// bridge gives it, so a hung Dispatch keeps the bridge's exit inside the time the bridge has left;
// nothing is logged of it.
func TestHeldCloseWaitsForTheSessionsCountOnlyUntilItsBound(t *testing.T) {
	t.Parallel()
	server, requests := heldDispatch(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	logged := &heldLog{}
	r := newTestHeldReporter(t, server, logged, heldClock{bounds: make(chan chan time.Time, 8)})
	r.Session(0, HeldNone)
	testwait.Receive(t, "the count Dispatch holds", requests)
	bound := make(chan time.Time, 1)
	closed := make(chan struct{})
	go func() {
		r.Close(bound)
		close(closed)
	}()
	if testwait.Holds(300*time.Millisecond, testwait.Poll, func() bool { return isClosed(closed) }) {
		t.Fatal("Close returned before its bound while Dispatch held the session's count")
	}
	bound <- time.Unix(0, 0)
	testwait.Receive(t, "Close to return at its bound", closed)
	untilHeldIdle(t, r)
	if logged.String() != "" {
		t.Errorf("Close logged:\n%s", logged)
	}
}

// isClosed is whether ch is closed.
func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// Close ends an attempt's report waiting to be made again at once: nothing of it is sent after.
func TestHeldCloseEndsAReportWaitingToBeMadeAgain(t *testing.T) {
	t.Parallel()
	server, requests := heldDispatch(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	timers := make(heldTimers, 64)
	r := newTestHeldReporter(t, server, io.Discard, timers)
	r.Attempt(HeldAttempt{MessageID: "a", Attempt: 1}, HeldRecordUnsaved)
	testwait.Receive(t, "the hold Dispatch fails", requests)
	timers.next(t, time.Second)
	closed := make(chan struct{})
	go func() {
		r.Close(make(chan time.Time))
		close(closed)
	}()
	testwait.Receive(t, "Close to end the report's wait and return", closed)
	requireNoRequest(t, requests, "a closed reporter sends nothing")
}

// The session's count waiting to be made again when Close comes, the newest the bridge asked
// for, goes at once, without waiting out its wait: an earlier failure does not hold back the
// bridge's count of 0 at its exit.
func TestHeldCloseSendsTheSessionsCountWaitingToBeMadeAgainAtOnce(t *testing.T) {
	t.Parallel()
	var failed atomic.Bool
	server, requests := heldDispatch(t, func(w http.ResponseWriter, r *http.Request) {
		if failed.CompareAndSwap(false, true) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	timers := make(heldTimers, 64)
	r := newTestHeldReporter(t, server, io.Discard, timers)
	r.Session(2, HeldRecordUnsaved)
	testwait.Receive(t, "the count Dispatch fails", requests)
	timers.next(t, time.Second)
	r.Session(0, HeldNone)
	closed := make(chan struct{})
	go func() {
		r.Close(make(chan time.Time))
		close(closed)
	}()
	requireHeldBody(t, testwait.Receive(t, "the count of 0 at Close", requests), `{"actor":{"id":"bridge-session","kind":"session"},"count":0}`)
	testwait.Receive(t, "Close to return once Dispatch took the count", closed)
}

// heldAttemptOf mirrors packages/claude-envoy/src/inbox-uuid.ts. Each derived row's uuid and
// legacy are what `bun -e` printed from inboxAttemptUUID and inboxUserUUID for its message and
// attempt; the refused rows break one rule each.
func TestHeldAttemptOfMirrorsTheInboxRowIDs(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, uuid, legacy, message string
		attempt                     int
	}{
		{"an uppercase UUID message id, attempt 1", "aabbccdd-1234-4567-89ab-123456789abd", "aabbccdd-1234-4567-89ab-123456789abc", "AABBCCDD-1234-4567-89AB-123456789ABC", 1},
		{"the largest attempt", "aabbccdd-1234-4567-89ab-123429876543", "aabbccdd-1234-4567-89ab-123456789abc", "aabbccdd-1234-4567-89ab-123456789abc", 0x7fffffff},
		{"a message id that is no UUID, hashed", "dff6a246-042e-5dec-9b0e-5fe2fbddc1d7", "dff6a246-042e-5dec-9b0e-5fe2fbddc1c6", "event:held-vector", 17},
		{"another hashed message id", "2184a32a-3bae-5ad7-96d7-45ec86794f2a", "2184a32a-3bae-5ad7-96d7-45ec8678ad6a", "not-a-uuid", 123456},
		{"a version 7 UUID, which the tag hashes", "e4b85a8f-b487-5e8d-a5c0-3d6f71c74aa1", "e4b85a8f-b487-5e8d-a5c0-3d6f71c74aa3", "018f3a2b-1c2d-7e3f-8a4b-5c6d7e8f9a0b", 2},
		{"a UUID of variant c, which the tag hashes", "9d4803bd-9b3f-5900-906f-52a23a7624ee", "9d4803bd-9b3f-5900-906f-52a23a7624ed", "aabbccdd-1234-4567-c9ab-123456789abc", 3},
		{"a legacy uuid that is not the message's tag", "aabbccdd-1234-4567-89ab-123456789abd", "aabbccdd-1234-4567-89ab-123456789abc", "event:held-vector", 0},
		{"a version 7 UUID's id taken as its own tag", "018f3a2b-1c2d-7e3f-8a4b-5c6d7e8f9a09", "018f3a2b-1c2d-7e3f-8a4b-5c6d7e8f9a0b", "018f3a2b-1c2d-7e3f-8a4b-5c6d7e8f9a0b", 0},
		{"attempt 0: the row is the tag", "aabbccdd-1234-4567-89ab-123456789abc", "aabbccdd-1234-4567-89ab-123456789abc", "aabbccdd-1234-4567-89ab-123456789abc", 0},
		{"an attempt past 0x7fffffff", "aabbccdd-1234-4567-89ab-1234d6789abc", "aabbccdd-1234-4567-89ab-123456789abc", "aabbccdd-1234-4567-89ab-123456789abc", 0},
		{"a row that differs above the low 32 bits", "aabbccdd-1234-4567-89ab-123556789abd", "aabbccdd-1234-4567-89ab-123456789abc", "aabbccdd-1234-4567-89ab-123456789abc", 0},
		{"a row whose low bits are not hex", "aabbccdd-1234-4567-89ab-1234zzzzzzzz", "aabbccdd-1234-4567-89ab-123456789abc", "aabbccdd-1234-4567-89ab-123456789abc", 0},
		{"a row whose low bits are uppercase", "aabbccdd-1234-4567-89ab-123456789ABD", "aabbccdd-1234-4567-89ab-123456789abc", "aabbccdd-1234-4567-89ab-123456789abc", 0},
		{"a row with a character past its end", "aabbccdd-1234-4567-89ab-123456789abd0", "aabbccdd-1234-4567-89ab-123456789abc", "aabbccdd-1234-4567-89ab-123456789abc", 0},
		{"a v7.3.0 line: its message id alone", "", "", "aabbccdd-1234-4567-89ab-123456789abc", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, ok := heldAttemptOf(row.uuid, row.legacy, row.message)
			want := HeldAttempt{MessageID: row.message, Attempt: row.attempt}
			if row.attempt == 0 && ok {
				t.Errorf("heldAttemptOf = %+v, want no attempt", got)
			}
			if row.attempt != 0 && (!ok || got != want) {
				t.Errorf("heldAttemptOf = %+v, %t; want %+v", got, ok, want)
			}
		})
	}
}

// A line that names its message alone is resolved off the loop from Dispatch's record of the
// message: only one attempt this session accepted that nothing settled is held, and its clear
// goes to that same attempt with no second read. None, several, another session's, an attempt
// not accepted and each settlement leave the attempt unreported.
func TestHeldMessageResolvesOneAcceptedUnsettledAttemptOfTheSession(t *testing.T) {
	t.Parallel()
	const accepted = `"accepted_at":"2026-12-14T00:00:00Z","accepted_as":"user_turn"`
	ours := func(attempt int, extra string) string {
		return fmt.Sprintf(`{"message_id":"m","attempt":%d,"session_id":"bridge-session","state":"sent",%s%s}`, attempt, accepted, extra)
	}
	thread := func(deliveries ...string) string {
		return `{"id":"m","deliveries":[` + strings.Join(deliveries, ",") + `],"replies":[]}`
	}
	for _, row := range []struct {
		name, answer string
		attempt      int
	}{
		{"none", thread(), 0},
		{"one", thread(`{"message_id":"m","attempt":3,"session_id":"bridge-session","state":"failed","error":"no session"}`, ours(4, "")), 4},
		{"one queued with a pending receipt", thread(strings.Replace(ours(4, `,"write_receipt":"pending"`), `"sent"`, `"queued"`, 1)), 4},
		{"one in a reply of the thread", `{"id":"root","deliveries":[` + ours(9, "") + `],"replies":[{"id":"m","deliveries":[` + ours(4, "") + `]}]}`, 4},
		{"one in a thread whose text is long", `{"id":"m","body":"` + strings.Repeat("words ", 20000) + `","deliveries":[` + ours(4, "") + `],"replies":[]}`, 4},
		{"several", thread(ours(3, ""), ours(4, "")), 0},
		{"another session's", thread(strings.Replace(ours(4, ""), "bridge-session", "other-session", 1)), 0},
		{"not accepted", thread(`{"message_id":"m","attempt":4,"session_id":"bridge-session","state":"sent","accepted_at":null}`), 0},
		{"replied", thread(ours(4, `,"reply_id":"r"`)), 0},
		{"withdrawn", thread(ours(4, `,"withdrawn_at":"2026-12-14T00:00:01Z"`)), 0},
		{"failed", thread(strings.Replace(ours(4, ""), `"sent"`, `"failed"`, 1)), 0},
		{"written", thread(ours(4, `,"write_receipt":"written","written_at":"2026-12-14T00:00:01Z"`)), 0},
		{"expired by Dispatch", thread(strings.Replace(ours(4, `,"write_receipt":"unconfirmed","write_receipt_expired_at":"2026-12-14T00:00:01Z"`), `"sent"`, `"failed"`, 1)), 0},
		{"in a state this bridge does not know", thread(strings.Replace(ours(4, ""), `"sent"`, `"settled_later"`, 1)), 0},
		{"another message's", `{"id":"root","deliveries":[` + ours(4, "") + `],"replies":[]}`, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server, requests := heldDispatch(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_, _ = io.WriteString(w, row.answer)
				}
			})
			logged := &heldLog{}
			r := newTestHeldReporter(t, server, logged, nil)
			r.Message("m", HeldRecordUnsaved)
			read := testwait.Receive(t, "the read of the message", requests)
			if read.method != http.MethodGet || read.path != "/api/v2/messages/m" || read.query != "session=bridge-session" {
				t.Fatalf("read %s %s?%s, want GET /api/v2/messages/m?session=bridge-session", read.method, read.path, read.query)
			}
			untilHeldIdle(t, r)
			if row.attempt == 0 {
				requireNoRequest(t, requests, "no attempt is held where Dispatch's record names no single one")
				return
			}
			held := testwait.Receive(t, "the hold of the one attempt", requests)
			route := fmt.Sprintf("/api/v2/messages/m/deliveries/%d/held-reports", row.attempt)
			if held.path != route {
				t.Fatalf("hold posted to %s, want %s", held.path, route)
			}
			requireHeldBody(t, held, heldSavedBody)
			untilHeldIdle(t, r)
			r.Message("m", HeldNone)
			cleared := testwait.Receive(t, "the clear of the held attempt", requests)
			if cleared.method != http.MethodPost || cleared.path != route {
				t.Fatalf("the clear is %s %s, want POST %s with no second read", cleared.method, cleared.path, route)
			}
			requireHeldBody(t, cleared, heldClearBody)
			untilHeldIdle(t, r)
			requireNoRequest(t, requests, "the clear is the attempt's last report")
		})
	}
}

// A clear of a message this reporter holds nothing of — the take a restarted bridge's journal
// shows, of a hold an earlier bridge sent — reads Dispatch's record of the message and clears
// only the one attempt this session accepted that Dispatch shows held, settled or not. None held,
// several, another session's and one not accepted are left as they are.
func TestHeldMessageClearOfAHoldThisReporterDidNotSendClearsTheOneHeldAttempt(t *testing.T) {
	t.Parallel()
	const accepted = `"accepted_at":"2026-12-14T00:00:00Z","accepted_as":"user_turn"`
	const held = `,"held_reason":"record_unsaved","held_at":"2026-12-14T00:00:01Z"`
	ours := func(attempt int, extra string) string {
		return fmt.Sprintf(`{"message_id":"m","attempt":%d,"session_id":"bridge-session","state":"sent",%s%s}`, attempt, accepted, extra)
	}
	thread := func(deliveries ...string) string {
		return `{"id":"m","deliveries":[` + strings.Join(deliveries, ",") + `],"replies":[]}`
	}
	for _, row := range []struct {
		name, answer string
		attempt      int
	}{
		{"one held", thread(`{"message_id":"m","attempt":3,"session_id":"bridge-session","state":"failed","held_reason":null}`, ours(4, held)), 4},
		{"one held whose receipt is written", thread(ours(4, held+`,"write_receipt":"written","written_at":"2026-12-14T00:00:02Z"`)), 4},
		{"none held", thread(ours(4, `,"held_reason":null,"held_at":null`)), 0},
		{"two held", thread(ours(3, held), ours(4, held)), 0},
		{"another session's held", thread(strings.Replace(ours(4, held), "bridge-session", "other-session", 1)), 0},
		{"held and not accepted", thread(`{"message_id":"m","attempt":4,"session_id":"bridge-session","state":"sent","accepted_at":null` + held + `}`), 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server, requests := heldDispatch(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_, _ = io.WriteString(w, row.answer)
				}
			})
			r := newTestHeldReporter(t, server, io.Discard, nil)
			r.Message("m", HeldNone)
			read := testwait.Receive(t, "the read of the message", requests)
			if read.method != http.MethodGet || read.path != "/api/v2/messages/m" || read.query != "session=bridge-session" {
				t.Fatalf("read %s %s?%s, want GET /api/v2/messages/m?session=bridge-session", read.method, read.path, read.query)
			}
			untilHeldIdle(t, r)
			if row.attempt == 0 {
				requireNoRequest(t, requests, "no hold is cleared where Dispatch's record shows no single held attempt of this session")
				return
			}
			cleared := testwait.Receive(t, "the clear of the held attempt", requests)
			if route := fmt.Sprintf("/api/v2/messages/m/deliveries/%d/held-reports", row.attempt); cleared.path != route {
				t.Fatalf("the clear posted to %s, want %s", cleared.path, route)
			}
			requireHeldBody(t, cleared, heldClearBody)
			requireNoRequest(t, requests, "the clear is the one report")
		})
	}
}

// A line that names its message alone is held once Dispatch's record of the message can be read:
// a read Dispatch fails with a 5xx, does not answer within its call's bound, or refuses for a
// query key an older Dispatch does not know yet, is made again once readBackoff has passed on
// the reporter's clock, and the hold goes to the one attempt the read that lands finds. A read
// Dispatch refuses as of no such message, or answers with more than the bridge reads of a
// thread, is its last word: nothing is read again, and nothing is held.
func TestHeldMessageWhoseReadFailsIsReadAgain(t *testing.T) {
	t.Parallel()
	const thread = `{"id":"m","deliveries":[{"message_id":"m","attempt":4,"session_id":"bridge-session","state":"sent","accepted_at":"2026-12-14T00:00:00Z"}],"replies":[]}`
	for _, row := range []struct {
		name    string
		first   func(w http.ResponseWriter, r *http.Request)
		unbound bool
		again   bool
	}{
		{name: "a 503", first: func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"code":"UNAVAILABLE"}`, http.StatusServiceUnavailable)
		}, again: true},
		{name: "no answer within the call's bound", first: func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, unbound: true, again: true},
		{name: "a query key an older Dispatch does not know", first: func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"code":"QUERY_KEY_UNKNOWN"}`, http.StatusBadRequest)
		}, again: true},
		{name: "no such message", first: func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"code":"MESSAGE_NOT_FOUND"}`, http.StatusNotFound)
		}},
		{name: "a thread longer than the bridge reads", first: func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"id":"m","body":"`+strings.Repeat("w", heldThreadBytes)+`","deliveries":[],"replies":[]}`)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var reads atomic.Int32
			server, requests := heldDispatch(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method != http.MethodGet:
				case reads.Add(1) == 1:
					row.first(w, r)
				default:
					_, _ = io.WriteString(w, thread)
				}
			})
			timers := make(heldTimers, 64)
			r := newTestHeldReporter(t, server, io.Discard, timers)
			r.Message("m", HeldRecordUnsaved)
			if read := testwait.Receive(t, "the first read of the message", requests); read.method != http.MethodGet || read.path != "/api/v2/messages/m" {
				t.Fatalf("the first request is %s %s, want the read of the message", read.method, read.path)
			}
			if row.unbound {
				timers.next(t, heldReportTimeout).fires <- time.Unix(0, 0)
			}
			if !row.again {
				untilHeldIdle(t, r)
				requireNoRequest(t, requests, "a read that is Dispatch's last word is not made again, and holds nothing")
				return
			}
			again := timers.next(t, time.Second)
			requireNoRequest(t, requests, "a failed read is made again only once its wait has passed")
			again.fires <- time.Unix(0, 0)
			if read := testwait.Receive(t, "the read made again", requests); read.method != http.MethodGet || read.path != "/api/v2/messages/m" {
				t.Fatalf("the request after the wait is %s %s, want the read of the message again", read.method, read.path)
			}
			held := testwait.Receive(t, "the hold of the attempt the read found", requests)
			if held.path != "/api/v2/messages/m/deliveries/4/held-reports" {
				t.Fatalf("the hold went to %s, want attempt 4's route", held.path)
			}
			requireHeldBody(t, held, heldSavedBody)
			untilHeldIdle(t, r)
			requireNoRequest(t, requests, "the hold is sent once")
		})
	}
}

// Dispatch answers a held report with the attempt and the message's stored body, which can be
// long: a report it took is not logged as a failure, however long its answer.
func TestHeldReportDispatchTookWithALongAnswerLogsNothing(t *testing.T) {
	t.Parallel()
	server, requests := heldDispatch(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"message_id":"a","attempt":1,"body":"`+strings.Repeat("words ", 20000)+`"}`)
	})
	logged := &heldLog{}
	r := newTestHeldReporter(t, server, logged, nil)
	r.Attempt(HeldAttempt{MessageID: "a", Attempt: 1}, HeldRecordUnsaved)
	testwait.Receive(t, "the hold", requests)
	untilHeldIdle(t, r)
	if logged.String() != "" {
		t.Errorf("a report Dispatch took was logged:\n%s", logged)
	}
}

// A clear that comes while the message is being read is never followed by the hold.
func TestHeldMessageClearedDuringItsReadIsNotLeftHeld(t *testing.T) {
	t.Parallel()
	gate := make(chan struct{})
	var opened sync.Once
	open := func() { opened.Do(func() { close(gate) }) }
	t.Cleanup(open)
	server, requests := heldDispatch(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			select {
			case <-gate:
			case <-r.Context().Done():
			}
			_, _ = io.WriteString(w, `{"id":"m","deliveries":[{"attempt":8,"session_id":"bridge-session","state":"sent","accepted_at":"2026-12-14T00:00:00Z"}],"replies":[]}`)
		}
	})
	r := newTestHeldReporter(t, server, io.Discard, nil)
	r.Message("m", HeldRecordUnsaved)
	testwait.Receive(t, "the read Dispatch holds", requests)
	r.Message("m", HeldNone)
	open()
	untilHeldIdle(t, r)
	for len(requests) > 0 {
		requireHeldBody(t, <-requests, heldClearBody)
	}
}

// A configuration that names no Dispatch, no session or no client reports nothing, and its
// reporter can be called and closed.
func TestHeldReporterOfAPaneWithoutDispatchIsANoOp(t *testing.T) {
	t.Parallel()
	server, requests := heldDispatch(t, nil)
	for _, cfg := range []HeldReporterConfig{
		{SessionID: "bridge-session", HTTP: server.Client()},
		{DispatchURL: server.URL, HTTP: server.Client()},
		{DispatchURL: server.URL, SessionID: "bridge-session"},
	} {
		r := NewHeldReporter(cfg)
		r.Attempt(HeldAttempt{MessageID: "a", Attempt: 1}, HeldRecordUnsaved)
		r.Session(1, HeldRecordUnsaved)
		r.Message("m", HeldRecordUnsaved)
		// A reporter that does send is waited for, so what it sent is in requests before the
		// row reads them.
		if reports, _ := r.(*heldReports); reports != nil {
			untilHeldIdle(t, reports)
		}
		r.Close(heldBoundPassed())
	}
	requireNoRequest(t, requests, "an unconfigured reporter sends nothing")
}

// Withdrawal reads Dispatch's record of a message as the bridge's session, the route the message
// lookup reads, and finds the attempt by the Envoy envelope a card carries: withdrawn where a
// stop's answer named it (withdrawn_at), or where claude-envoy 7.3.0 failed it with its refusal of
// a Send the bridge withdrew and Dispatch did not expire it itself. Any other attempt, another
// envelope's or another session's, decides nothing, and a read Dispatch refuses or never answers
// is no answer either way.
func TestHeldWithdrawalIsDispatchsRecordOfTheCardsAttempt(t *testing.T) {
	t.Parallel()
	const refusal = `"error":"Claude Code did not run this message: the Legion bridge withdrew it (withdrawn by a stop of turn t). Send it again to run it."`
	attempt := func(session, envelope, fields string) string {
		return fmt.Sprintf(`{"attempt":1,"session_id":%q,"envelope_id":%q,"accepted_at":"2026-12-14T00:00:00Z","accepted_as":"user_turn",%s}`, session, envelope, fields)
	}
	for _, row := range []struct {
		name       string
		deliveries string
		status     int
		withdrawn  bool
		unread     bool
	}{
		{name: "a stop's answer named it", deliveries: attempt("bridge-session", "card", `"state":"sent","withdrawn_at":"2026-12-14T00:00:01Z"`), withdrawn: true},
		{name: "7.3.0 posted the bridge's withdrawal", deliveries: attempt("bridge-session", "card", `"state":"failed",`+refusal), withdrawn: true},
		{name: "Dispatch expired it", deliveries: attempt("bridge-session", "card", `"state":"failed",`+refusal+`,"write_receipt_expired_at":"2026-12-14T00:00:02Z"`)},
		{name: "another failure", deliveries: attempt("bridge-session", "card", `"state":"failed","error":"the session closed"`)},
		{name: "nothing withdrew it", deliveries: attempt("bridge-session", "card", `"state":"sent"`)},
		{name: "another envelope's withdrawal", deliveries: attempt("bridge-session", "other", `"state":"sent","withdrawn_at":"2026-12-14T00:00:01Z"`)},
		{name: "another session's withdrawal", deliveries: attempt("other-session", "card", `"state":"sent","withdrawn_at":"2026-12-14T00:00:01Z"`)},
		{name: "Dispatch refuses the read", status: http.StatusServiceUnavailable, unread: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server, requests := heldDispatch(t, func(w http.ResponseWriter, r *http.Request) {
				if row.status != 0 {
					http.Error(w, `{"code":"UNAVAILABLE"}`, row.status)
					return
				}
				_, _ = fmt.Fprintf(w, `{"id":"message","deliveries":[%s],"replies":[]}`, row.deliveries)
			})
			r := newTestHeldReporter(t, server, io.Discard, nil)
			read := testwait.Receive(t, "the withdrawal's read", r.Withdrawal("message", "card"))
			if read.Withdrawn != row.withdrawn || (read.Err != nil) != row.unread {
				t.Fatalf("Withdrawal = %+v; want withdrawn %v, unread %v", read, row.withdrawn, row.unread)
			}
			wire := testwait.Receive(t, "the read", requests)
			if wire.method != http.MethodGet || wire.path != "/api/v2/messages/message" || wire.query != "session=bridge-session" {
				t.Fatalf("the read was %s %s?%s, want GET /api/v2/messages/message?session=bridge-session", wire.method, wire.path, wire.query)
			}
		})
	}
	t.Run("a pane that names no Dispatch", func(t *testing.T) {
		t.Parallel()
		read := testwait.Receive(t, "the withdrawal's read", NewHeldReporter(HeldReporterConfig{}).Withdrawal("message", "card"))
		if read.Withdrawn || read.Err == nil {
			t.Fatalf("Withdrawal = %+v, want no answer either way", read)
		}
	})
}

// WithdrawalReply reads Dispatch's record of a message the bridge withdrew, as the bridge's session,
// and, where it shows no attempt of this session withdrawn or refused, posts claude-envoy 7.3.0's
// reply for a Send the bridge withdrew to the reply route, as the session, naming the one attempt
// this session accepted that nothing settled. It posts nothing where the record shows the
// withdrawal already, or names no such attempt or several; a read or a post Dispatch refuses is an
// error, which the bridge tries again.
func TestHeldWithdrawalReplyPostsToTheOneOpenAttempt(t *testing.T) {
	t.Parallel()
	const (
		refusal = `"error":"Claude Code did not run this message: the Legion bridge withdrew it (withdrawn by a stop of turn t). Send it again to run it."`
		reply   = `{"actor":{"id":"bridge-session","kind":"session"},"attempt":2,"error":"Claude Code did not run this message: the Legion bridge withdrew it (withdrawn by a stop of turn t). Send it again to run it."}`
	)
	attempt := func(n int, session, fields string) string {
		return fmt.Sprintf(`{"attempt":%d,"session_id":%q,"envelope_id":"card","accepted_at":"2026-12-14T00:00:00Z","accepted_as":"user_turn",%s}`, n, session, fields)
	}
	open := attempt(2, "bridge-session", `"state":"sent"`)
	for _, row := range []struct {
		name       string
		deliveries string
		read, post int
		posted     bool
		failed     bool
	}{
		{name: "accepted and unsettled", deliveries: open, posted: true},
		{name: "beside a settled earlier attempt", deliveries: attempt(1, "bridge-session", `"state":"failed","error":"the session closed"`) + "," + open, posted: true},
		{name: "a stop's answer named it", deliveries: attempt(2, "bridge-session", `"state":"sent","withdrawn_at":"2026-12-14T00:00:01Z"`)},
		{name: "7.3.0 posted the bridge's withdrawal", deliveries: attempt(2, "bridge-session", `"state":"failed",`+refusal)},
		{name: "an earlier attempt withdrawn", deliveries: attempt(1, "bridge-session", `"state":"sent","withdrawn_at":"2026-12-14T00:00:01Z"`) + "," + open},
		{name: "answered", deliveries: attempt(2, "bridge-session", `"state":"sent","reply_id":"reply"`)},
		{name: "two open attempts", deliveries: attempt(1, "bridge-session", `"state":"sent"`) + "," + open},
		{name: "another session's attempt", deliveries: attempt(2, "other-session", `"state":"sent"`)},
		{name: "Dispatch refuses the read", read: http.StatusServiceUnavailable, failed: true},
		{name: "Dispatch refuses the post", deliveries: open, post: http.StatusServiceUnavailable, posted: true, failed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server, requests := heldDispatch(t, func(w http.ResponseWriter, r *http.Request) {
				switch status := map[string]int{http.MethodGet: row.read, http.MethodPost: row.post}[r.Method]; {
				case status != 0:
					http.Error(w, `{"code":"UNAVAILABLE"}`, status)
				case r.Method == http.MethodGet:
					_, _ = fmt.Fprintf(w, `{"id":"message","deliveries":[%s],"replies":[]}`, row.deliveries)
				default:
					_, _ = io.WriteString(w, `{"attempt":2,"state":"failed"}`)
				}
			})
			r := newTestHeldReporter(t, server, io.Discard, nil)
			got := testwait.Receive(t, "the reply's end", r.WithdrawalReply("message", "withdrawn by a stop of turn t"))
			if (got.Err != nil) != row.failed || got.Attempt != map[bool]int{true: 2}[row.posted && !row.failed] {
				t.Fatalf("WithdrawalReply = %+v, want failed %v and attempt 2 named only where posted", got, row.failed)
			}
			read := testwait.Receive(t, "the read", requests)
			if read.method != http.MethodGet || read.path != "/api/v2/messages/message" || read.query != "session=bridge-session" {
				t.Fatalf("the read was %s %s?%s, want GET /api/v2/messages/message?session=bridge-session", read.method, read.path, read.query)
			}
			untilHeldIdle(t, r)
			if !row.posted {
				requireNoRequest(t, requests, "nothing is to post")
				return
			}
			post := testwait.Receive(t, "the reply", requests)
			if post.path != "/api/v1/messages/message/reply" || post.query != "" {
				t.Fatalf("the reply went to %s?%s, want /api/v1/messages/message/reply", post.path, post.query)
			}
			requireHeldBody(t, post, reply)
			requireNoRequest(t, requests, "the reply is posted once")
		})
	}
	t.Run("a pane that names no Dispatch", func(t *testing.T) {
		t.Parallel()
		if got := testwait.Receive(t, "the reply's end", NewHeldReporter(HeldReporterConfig{}).WithdrawalReply("message", "withdrawn")); got.Err == nil || got.Attempt != 0 {
			t.Fatal("WithdrawalReply with no Dispatch answered nil, want why nothing was posted")
		}
	})
}

// GivenUpReply posts the error reply of a person's Send the bridge gave up at its third lasting
// drop, by the drop, word for word the current claude-envoy's (GIVEN_UP_REPLIES in
// packages/claude-envoy/src/user-turn-router.ts), as the bridge's session, to the reply route,
// naming the one attempt this session accepted that nothing settled. A Send no attempt of this
// session accepted keeps "Sent to …": nothing is posted for it, nor for an attempt something
// settled already, the reply among them.
func TestHeldGivenUpReplyPostsTheDropsReplyToTheOneOpenAttempt(t *testing.T) {
	t.Parallel()
	attempt := func(n int, fields string) string {
		return fmt.Sprintf(`{"attempt":%d,"session_id":"bridge-session","envelope_id":"card",%s}`, n, fields)
	}
	accepted := `"accepted_at":"2026-12-14T00:00:00Z","accepted_as":"user_turn",`
	open := attempt(2, accepted+`"state":"sent"`)
	for _, row := range []struct {
		name, drop, deliveries, reply string
	}{
		{name: "a hook's drop", drop: droppedByHook, deliveries: open,
			reply: "Claude Code did not run this message: a hook in the session blocked it. Send it again to run it."},
		{name: "a prompt_check result", drop: droppedAtPromptCheck, deliveries: open,
			reply: "Claude Code did not run this message: it refused it before the turn began. Send it again to run it."},
		{name: "never accepted", drop: droppedByHook, deliveries: attempt(2, `"state":"sent"`)},
		{name: "its reply posted already", drop: droppedByHook, deliveries: attempt(2, accepted+`"state":"failed","error":"Claude Code did not run this message: a hook in the session blocked it. Send it again to run it."`)},
		{name: "a stop withdrew it", drop: droppedByHook, deliveries: attempt(2, accepted+`"state":"sent","withdrawn_at":"2026-12-14T00:00:01Z"`)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server, requests := heldDispatch(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_, _ = fmt.Fprintf(w, `{"id":"message","deliveries":[%s],"replies":[]}`, row.deliveries)
					return
				}
				_, _ = io.WriteString(w, `{"attempt":2,"state":"failed"}`)
			})
			r := newTestHeldReporter(t, server, io.Discard, nil)
			got := testwait.Receive(t, "the reply's end", r.GivenUpReply("message", row.drop))
			if got.Err != nil || got.Attempt != map[bool]int{true: 2}[row.reply != ""] {
				t.Fatalf("GivenUpReply = %+v, want attempt 2 named only where posted", got)
			}
			if read := testwait.Receive(t, "the read", requests); read.method != http.MethodGet || read.path != "/api/v2/messages/message" {
				t.Fatalf("the read was %s %s, want GET /api/v2/messages/message", read.method, read.path)
			}
			untilHeldIdle(t, r)
			if row.reply == "" {
				requireNoRequest(t, requests, "nothing is to post")
				return
			}
			post := testwait.Receive(t, "the reply", requests)
			if post.path != "/api/v1/messages/message/reply" {
				t.Fatalf("the reply went to %s, want /api/v1/messages/message/reply", post.path)
			}
			requireHeldBody(t, post, `{"actor":{"id":"bridge-session","kind":"session"},"attempt":2,"error":"`+row.reply+`"}`)
			requireNoRequest(t, requests, "the reply is posted once")
		})
	}
}

// CannotTellReply posts the cannot-tell reply of an older plugin's Send the first-start rule
// refused, word for word the current claude-envoy's (NATIVE_WRITE_UNKNOWN_REPLY in
// packages/claude-envoy/src/user-turn-router.ts), with reason transcript_unread, which Dispatch
// reads as not yet known and which leaves the attempt as it stands, as the bridge's session, to the
// reply route, naming the one attempt this session accepted that nothing settled. Nothing is posted
// for an attempt no session accepted, one settled, one withdrawn, or one whose reply gave a reason
// already, which Dispatch holds.
func TestHeldCannotTellReplyPostsTheReplyWithItsReasonToTheOneOpenAttempt(t *testing.T) {
	t.Parallel()
	attempt := func(n int, fields string) string {
		return fmt.Sprintf(`{"attempt":%d,"session_id":"bridge-session","envelope_id":"card",%s}`, n, fields)
	}
	accepted := `"accepted_at":"2026-12-14T00:00:00Z","accepted_as":"user_turn",`
	for _, row := range []struct {
		name, deliveries string
		posted           bool
	}{
		{name: "an older plugin's acceptance", deliveries: attempt(2, accepted+`"state":"sent"`), posted: true},
		{name: "held undecided_input", deliveries: attempt(2, accepted+`"state":"sent","held_reason":"undecided_input"`), posted: true},
		{name: "never accepted", deliveries: attempt(2, `"state":"sent"`)},
		{name: "its reason posted already", deliveries: attempt(2, accepted+`"state":"sent","reply_reason":"transcript_unread"`)},
		{name: "failed", deliveries: attempt(2, accepted+`"state":"failed","error":"Claude Code did not run this message: a hook in the session blocked it. Send it again to run it."`)},
		{name: "a stop withdrew it", deliveries: attempt(2, accepted+`"state":"sent","withdrawn_at":"2026-12-14T00:00:01Z"`)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server, requests := heldDispatch(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_, _ = fmt.Fprintf(w, `{"id":"message","deliveries":[%s],"replies":[]}`, row.deliveries)
					return
				}
				_, _ = io.WriteString(w, `{"attempt":2,"state":"sent","reply_reason":"transcript_unread"}`)
			})
			r := newTestHeldReporter(t, server, io.Discard, nil)
			got := testwait.Receive(t, "the reply's end", r.CannotTellReply("message"))
			if got.Err != nil || got.Attempt != map[bool]int{true: 2}[row.posted] {
				t.Fatalf("CannotTellReply = %+v, want attempt 2 named only where posted", got)
			}
			if read := testwait.Receive(t, "the read", requests); read.method != http.MethodGet || read.path != "/api/v2/messages/message" {
				t.Fatalf("the read was %s %s, want GET /api/v2/messages/message", read.method, read.path)
			}
			untilHeldIdle(t, r)
			if !row.posted {
				requireNoRequest(t, requests, "nothing is to post")
				return
			}
			post := testwait.Receive(t, "the reply", requests)
			if post.path != "/api/v1/messages/message/reply" {
				t.Fatalf("the reply went to %s, want /api/v1/messages/message/reply", post.path)
			}
			requireHeldBody(t, post, `{"actor":{"id":"bridge-session","kind":"session"},"attempt":2,"error":"Claude Code cannot tell whether this message reached the session. It may already have arrived, so it was not sent again. If you send it again, it may run twice.","reason":"transcript_unread"}`)
			requireNoRequest(t, requests, "the reply is posted once")
		})
	}
}
