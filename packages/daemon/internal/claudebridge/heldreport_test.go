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
	t.Cleanup(reporter.Close)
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

func (c heldClock) After(d time.Duration) <-chan time.Time {
	if c.asked != nil {
		c.asked <- d
	}
	fires := make(chan time.Time, 1)
	c.bounds <- fires
	return fires
}

// A Dispatch that takes reports and never answers holds no call: each report is given up at its
// bound on the bridge's clock, and each kind of failure is logged once, naming the bound.
func TestHeldReportsADispatchNeverAnswersEndAtTheirBoundAndLogOnce(t *testing.T) {
	t.Parallel()
	server, requests := heldDispatch(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	clock := heldClock{bounds: make(chan chan time.Time, 8)}
	logged := &heldLog{}
	r := newTestHeldReporter(t, server, logged, clock)
	for round := range 2 {
		returned := make(chan struct{})
		go func() {
			r.Attempt(HeldAttempt{MessageID: "a", Attempt: 1}, HeldRecordUnsaved)
			r.Session(1, HeldRecordUnsaved)
			close(returned)
		}()
		testwait.Receive(t, "both calls to return while Dispatch answers nothing", returned)
		testwait.Receive(t, "a report Dispatch holds", requests)
		testwait.Receive(t, "the other report Dispatch holds", requests)
		for range 2 {
			testwait.Receive(t, "a report's bound", clock.bounds) <- time.Unix(0, 0)
		}
		untilHeldIdle(t, r)
		if lines := strings.Count(logged.String(), "\n"); lines != 2 {
			t.Fatalf("after round %d the reporter logged %d lines, want one for each route's timeout:\n%s", round, lines, logged)
		}
	}
	for _, want := range []string{"attempt 1 of message a", "held count", heldReportTimeout.String()} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("the log does not say %q:\n%s", want, logged)
		}
	}
}

// A refusal — an older Dispatch's 404 for a route it lacks, a 400 for a field it does not know,
// an outage — is logged once for each status and code and dropped: nothing is sent again.
func TestHeldRefusalsAreDroppedAndLoggedOncePerKind(t *testing.T) {
	t.Parallel()
	var status atomic.Int32
	server, requests := heldDispatch(t, func(w http.ResponseWriter, r *http.Request) {
		code := int(status.Load())
		w.WriteHeader(code)
		_, _ = fmt.Fprintf(w, `{"code":"CODE_%d","error":"refused with %d"}`, code, code)
	})
	logged := &heldLog{}
	r := newTestHeldReporter(t, server, logged, nil)
	for _, code := range []int{404, 404, 400, 400, 503, 503} {
		status.Store(int32(code))
		r.Attempt(HeldAttempt{MessageID: "a", Attempt: 1}, HeldRecordUnsaved)
		testwait.Receive(t, "the report Dispatch refuses", requests)
		untilHeldIdle(t, r)
		requireNoRequest(t, requests, "a refused report is dropped")
	}
	if lines := strings.Count(logged.String(), "\n"); lines != 3 {
		t.Errorf("logged %d lines, want one for each refusal's status and code:\n%s", lines, logged)
	}
	for _, want := range []string{"404", "CODE_404", "400", "CODE_400", "503", "refused with 503"} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("the log does not say %q:\n%s", want, logged)
		}
	}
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
		r.Close()
		r.Close()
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
// it ends: the bridge reports the count 0 as it exits, and Close is its last call.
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
		r.Close()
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

// A Dispatch that never answers the session's last count holds Close only until a bound of its
// own, 3 s on the reporter's clock and shorter than a report's, so a hung Dispatch adds little to
// the bridge's shutdown; nothing is logged of it.
func TestHeldCloseWaitsForTheSessionsCountOnlyUntilItsBound(t *testing.T) {
	t.Parallel()
	server, requests := heldDispatch(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	clock := heldClock{bounds: make(chan chan time.Time, 8), asked: make(chan time.Duration, 8)}
	logged := &heldLog{}
	r := newTestHeldReporter(t, server, logged, clock)
	r.Session(0, HeldNone)
	testwait.Receive(t, "the count Dispatch holds", requests)
	testwait.Receive(t, "the count's own bound", clock.bounds)
	testwait.Receive(t, "the length of the count's own bound", clock.asked)
	closed := make(chan struct{})
	go func() {
		r.Close()
		close(closed)
	}()
	if got := testwait.Receive(t, "the length of Close's bound", clock.asked); got != 3*time.Second {
		t.Errorf("Close waits %s for the session's last count, want 3s", got)
	}
	bound := testwait.Receive(t, "Close's bound", clock.bounds)
	select {
	case <-closed:
		t.Fatal("Close returned before its bound while Dispatch held the session's count")
	default:
	}
	bound <- time.Unix(0, 0)
	testwait.Receive(t, "Close to return at its bound", closed)
	untilHeldIdle(t, r)
	if logged.String() != "" {
		t.Errorf("Close logged:\n%s", logged)
	}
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
		r.Close()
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
