package claudebridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type r1TurnTimer struct {
	delay time.Duration
	at    time.Time
}

type r1TurnClock struct {
	*clocktest.Fake
	armed chan r1TurnTimer
}

func (c *r1TurnClock) After(d time.Duration) <-chan time.Time {
	at := c.Now().Add(d)
	fired := c.Fake.After(d)
	c.armed <- r1TurnTimer{delay: d, at: at}
	return fired
}

type r1TurnTransport func(*http.Request) (*http.Response, error)

func (f r1TurnTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

type r1TurnReply struct {
	status int
	body   io.ReadCloser
	err    error
}

type r1TurnAttempt struct {
	request *http.Request
	report  claim.TurnOutcomeRequest
	reply   chan r1TurnReply
}

func (a r1TurnAttempt) answer(status int, body string) {
	a.reply <- r1TurnReply{status: status, body: io.NopCloser(strings.NewReader(body))}
}

type r1TurnWait struct {
	clock    *r1TurnClock
	reports  *turnReports
	attempts chan r1TurnAttempt
	done     chan struct{}
	stop     chan struct{}
	logged   testlog.Buffer
	seen     bool
}

func newR1TurnWait(t *testing.T) *r1TurnWait {
	t.Helper()
	h := &r1TurnWait{
		clock:    &r1TurnClock{Fake: clocktest.New(time.Unix(0, 0)), armed: make(chan r1TurnTimer, 256)},
		attempts: make(chan r1TurnAttempt, 16), done: make(chan struct{}), stop: make(chan struct{}),
	}
	h.reports = &turnReports{
		ctx:       testwait.Context(t),
		url:       "http://daemon.internal.example/legion/v1/claims/turn-outcome",
		bootToken: testBootToken, generation: 4, clock: h.clock, log: log.New(&h.logged, "", 0),
		client: &http.Client{Transport: r1TurnTransport(func(request *http.Request) (*http.Response, error) {
			var report claim.TurnOutcomeRequest
			if err := json.NewDecoder(request.Body).Decode(&report); err != nil {
				return nil, err
			}
			attempt := r1TurnAttempt{request: request, report: report, reply: make(chan r1TurnReply, 1)}
			select {
			case h.attempts <- attempt:
			case <-h.stop:
				return nil, errors.New("test peer stopped")
			}
			select {
			case reply := <-attempt.reply:
				if reply.err != nil {
					return nil, reply.err
				}
				return &http.Response{StatusCode: reply.status, Status: fmt.Sprintf("%d %s", reply.status, http.StatusText(reply.status)), Header: make(http.Header), Body: reply.body, Request: request}, nil
			case <-request.Context().Done():
				return nil, request.Context().Err()
			case <-h.stop:
				return nil, errors.New("test peer stopped")
			}
		})},
	}
	t.Cleanup(func() {
		close(h.stop)
		h.clock.Advance(2 * time.Hour)
	})
	return h
}

func (h *r1TurnWait) start(report claim.TurnOutcomeRequest) {
	sessionID := h.reports.sessionID
	go func() {
		defer close(h.done)
		h.reports.post(report, sessionID)
	}()
}

func (h *r1TurnWait) next(t *testing.T) r1TurnAttempt {
	t.Helper()
	ctx := testwait.Context(t)
	for {
		select {
		case attempt := <-h.attempts:
			if attempt.request.Method != http.MethodPost || attempt.request.URL.Path != "/legion/v1/claims/turn-outcome" || attempt.request.Header.Get("Content-Type") != "application/json" {
				t.Fatalf("turn report request = %s %s, headers %v", attempt.request.Method, attempt.request.URL, attempt.request.Header)
			}
			h.seen = true
			return attempt
		case timer := <-h.clock.armed:
			if h.seen && timer.delay < 5*time.Minute && timer.at.After(h.clock.Now()) {
				h.clock.Set(timer.at)
			}
		case <-h.done:
			t.Fatalf("report ended at %s before the next attempt; log:\n%s", h.clock.Now().Sub(time.Unix(0, 0)), h.logged.String())
		case <-ctx.Done():
			t.Fatal("turn reporter neither retried nor ended")
		}
	}
}

func (h *r1TurnWait) attemptBound(t *testing.T) {
	t.Helper()
	ctx := testwait.Context(t)
	for {
		for _, at := range h.clock.Armed() {
			if at.After(h.clock.Now()) && !at.After(h.clock.Now().Add(5*time.Minute)) {
				return
			}
		}
		select {
		case <-h.clock.armed:
		case <-h.done:
			t.Fatalf("report ended before its attempt bound; log:\n%s", h.logged.String())
		case <-ctx.Done():
			t.Fatal("turn reporter armed no attempt bound")
		}
	}
}

func (h *r1TurnWait) ended(t *testing.T) {
	t.Helper()
	ctx := testwait.Context(t)
finished:
	for {
		select {
		case <-h.done:
			break finished
		case attempt := <-h.attempts:
			attempt.answer(http.StatusBadRequest, `{"error":"unexpected retry"}`)
			t.Fatal("a terminal answer started another turn-report attempt")
		case timer := <-h.clock.armed:
			if timer.delay < 5*time.Minute && timer.at.After(h.clock.Now()) {
				h.clock.Set(timer.at)
			}
		case <-ctx.Done():
			t.Fatalf("turn report did not end; log:\n%s", h.logged.String())
		}
	}
	select {
	case <-h.attempts:
		t.Fatal("a turn-report attempt remained after the report ended")
	default:
	}
}

func r1TurnReport() claim.TurnOutcomeRequest {
	return claim.TurnOutcomeRequest{BootToken: testBootToken, Generation: 4, Sequence: 7, Outcome: claim.TurnRefused, Message: "provider refused the turn", HTTPStatus: 529, Unprompted: true}
}

func TestR1TurnReportWait(t *testing.T) {
	h := newR1TurnWait(t)
	want := r1TurnReport()
	h.start(want)
	for range 3 {
		attempt := h.next(t)
		if attempt.report != want {
			t.Fatalf("attempt report = %+v, want unchanged %+v", attempt.report, want)
		}
		h.attemptBound(t)
		h.clock.Advance(5 * time.Minute)
		testwait.Receive(t, "the five-minute attempt to be cancelled", attempt.request.Context().Done())
	}
	last := h.next(t)
	if elapsed := h.clock.Now().Sub(time.Unix(0, 0)); elapsed <= 10*time.Minute || elapsed >= time.Hour {
		t.Fatalf("recovery attempt at %s, want after ten minutes and before the hour", elapsed)
	}
	if last.report != want {
		t.Fatalf("retried report = %+v, want unchanged %+v", last.report, want)
	}
	last.answer(http.StatusOK, `{"refusedRun":3}`)
	h.ended(t)
	if !strings.Contains(h.logged.String(), "3 refused turns") {
		t.Fatalf("successful retry did not retain the daemon's refusal count: %s", h.logged.String())
	}
}

func TestR1TurnReportAttemptCancellation(t *testing.T) {
	for _, body := range []bool{false, true} {
		t.Run(fmt.Sprintf("body=%t", body), func(t *testing.T) {
			h := newR1TurnWait(t)
			h.start(r1TurnReport())
			attempt := h.next(t)
			if body {
				started := make(chan struct{})
				attempt.reply <- r1TurnReply{status: http.StatusOK, body: &r1TurnHeldBody{ctx: attempt.request.Context(), started: started}}
				testwait.Receive(t, "the report to start reading the response body", started)
			}
			h.attemptBound(t)
			h.clock.Advance(5*time.Minute - time.Nanosecond)
			select {
			case <-attempt.request.Context().Done():
				t.Fatal("attempt cancelled before five minutes")
			default:
			}
			h.clock.Advance(time.Nanosecond)
			testwait.Receive(t, "the unanswered attempt to be cancelled at five minutes", attempt.request.Context().Done())
			next := h.next(t)
			next.answer(http.StatusOK, `{}`)
			h.ended(t)
		})
	}
}

type r1TurnHeldBody struct {
	ctx     context.Context
	started chan struct{}
}

func (b *r1TurnHeldBody) Read([]byte) (int, error) {
	if b.started != nil {
		close(b.started)
	}
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (*r1TurnHeldBody) Close() error { return nil }

func TestR1TurnReportHourExpiry(t *testing.T) {
	for _, where := range []string{"headers", "body", "backoff"} {
		t.Run(where, func(t *testing.T) {
			h := newR1TurnWait(t)
			h.start(r1TurnReport())
			first := h.next(t)
			h.attemptBound(t)
			h.clock.Advance(59 * time.Minute)
			testwait.Receive(t, "the first attempt's cancellation", first.request.Context().Done())
			last := h.next(t)
			if where == "body" {
				started := make(chan struct{})
				last.reply <- r1TurnReply{status: http.StatusOK, body: &r1TurnHeldBody{ctx: last.request.Context(), started: started}}
				testwait.Receive(t, "the last attempt to start reading its body", started)
			} else if where == "backoff" {
				last.answer(http.StatusServiceUnavailable, `<html>proxy unavailable</html>`)
				for {
					timer := testwait.Receive(t, "the retry backoff", h.clock.armed)
					if timer.delay < 5*time.Minute && timer.at.After(h.clock.Now()) {
						break
					}
				}
			}
			h.clock.Set(time.Unix(0, 0).Add(time.Hour))
			h.ended(t)
			testwait.Receive(t, "the hour to cancel the final request", last.request.Context().Done())
			if logged := h.logged.String(); !strings.Contains(logged, "could not report") || !strings.Contains(logged, "60 minutes") {
				t.Fatalf("expiry log = %q, want a failed report naming the hour", logged)
			}
		})
	}
}

func TestR1TurnReportResponseMatrix(t *testing.T) {
	for _, row := range []struct {
		name   string
		status int
		body   string
		retry  bool
	}{
		{"502 proxy", 502, `<html>bad gateway</html>`, true},
		{"502 uncoded refusal", 502, `{"error":"daemon stopping"}`, true},
		{"503 proxy", 503, `<html>unavailable</html>`, true},
		{"503 uncoded refusal", 503, `{"error":"daemon stopping"}`, true},
		{"504 proxy", 504, `<html>gateway timeout</html>`, true},
		{"504 uncoded refusal", 504, `{"error":"daemon stopping"}`, true},
		{"500 proxy", 500, `<html>proxy error</html>`, true},
		{"408 proxy", 408, `<html>proxy timeout</html>`, true},
		{"429 proxy", 429, `<html>proxy limited</html>`, true},
		{"501 proxy", 501, `<html>proxy error</html>`, true},
		{"505 proxy", 505, `<html>proxy error</html>`, true},
		{"500 uncoded refusal", 500, `{"error":"daemon refused"}`, false},
		{"500 coded refusal", 500, `{"error":"dispatch unavailable","code":"DISPATCH_UNAVAILABLE"}`, false},
		{"502 coded refusal", 502, `{"error":"daemon refused","code":"DISPATCH_UNAVAILABLE"}`, false},
		{"503 coded refusal", 503, `{"error":"daemon refused","code":"DISPATCH_UNAVAILABLE"}`, false},
		{"504 coded refusal", 504, `{"error":"daemon refused","code":"DISPATCH_UNAVAILABLE"}`, false},
		{"501 uncoded refusal", 501, `{"error":"daemon refused"}`, false},
		{"505 uncoded refusal", 505, `{"error":"daemon refused"}`, false},
		{"408 refusal", 408, `{"error":"daemon refused"}`, false},
		{"429 refusal", 429, `{"error":"daemon refused"}`, false},
		{"400 refusal", 400, `{"error":"invalid report"}`, false},
		{"401 refusal", 401, `{"error":"not authenticated"}`, false},
		{"403 refusal", 403, `{"error":"not permitted"}`, false},
		{"404 refusal", 404, `{"error":"retired claim","code":"CLAIM_NOT_FOUND"}`, false},
		{"409 refusal", 409, `{"error":"old generation"}`, false},
		{"invalid success", 200, `not json`, false},
		{"empty success", 200, ``, false},
		{"valid success", 200, `{}`, false},
		{"gateway empty code", 503, `{"error":"stopping","code":""}`, true},
		{"gateway invalid code", 503, `{"error":"stopping","code":7}`, true},
		{"gateway null code", 503, `{"error":"stopping","code":null}`, true},
		{"arbitrary nonempty daemon code", 503, `{"error":"refused","code":"NEW_DAEMON_CODE"}`, false},
		{"empty error is not refusal shaped", 500, `{"error":""}`, true},
		{"invalid error is not refusal shaped", 500, `{"error":7}`, true},
		{"uncoded refusal with extra fields", 500, `{"error":"refused","extra":true}`, false},
		{"500 empty code invalidates refusal", 500, `{"error":"refused","code":""}`, true},
		{"500 null code invalidates refusal", 500, `{"error":"refused","code":null}`, true},
		{"500 numeric code invalidates refusal", 500, `{"error":"refused","code":7}`, true},
		{"whitespace code is nonempty", 503, `{"error":"refused","code":" "}`, false},
		{"coded refusal with extra fields", 503, `{"error":"refused","code":"DISPATCH_UNAVAILABLE","extra":true}`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newR1TurnWait(t)
			want := r1TurnReport()
			h.start(want)
			first := h.next(t)
			first.answer(row.status, row.body)
			if row.retry {
				next := h.next(t)
				if next.report != want {
					t.Fatalf("retry report = %+v, want %+v", next.report, want)
				}
				next.answer(http.StatusOK, `{}`)
			}
			h.ended(t)
		})
	}
}

func TestR1TurnReportNetworkMatrix(t *testing.T) {
	for _, row := range []struct {
		name  string
		err   error
		retry bool
	}{
		{"refused", &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}, true},
		{"reset", &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}, true},
		{"closed", io.EOF, true},
		{"unexpected close", io.ErrUnexpectedEOF, true},
		{"broken pipe", syscall.EPIPE, true},
		{"host not found", &net.DNSError{Name: "daemon.internal.example", IsNotFound: true}, true},
		{"temporary DNS", &net.DNSError{Name: "daemon.internal.example", IsTemporary: true}, true},
		{"host unreachable", syscall.EHOSTUNREACH, true},
		{"network unreachable", syscall.ENETUNREACH, true},
		{"attempt timeout", context.DeadlineExceeded, true},
		{"nonnetwork local failure", errors.New("local report failure"), false},
		{"cancelled request", context.Canceled, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newR1TurnWait(t)
			h.start(r1TurnReport())
			first := h.next(t)
			first.reply <- r1TurnReply{err: row.err}
			if row.retry {
				next := h.next(t)
				next.answer(http.StatusOK, `{}`)
			}
			h.ended(t)
		})
	}
}

func TestR1TurnReportRetryRedactsCredentials(t *testing.T) {
	h := newR1TurnWait(t)
	h.reports.url = (&url.URL{Scheme: "http", Host: "madeuptail0123.invalid",
		User: url.UserPassword("legion", "madeuphead0123"), Path: "/legion/v1/claims/turn-outcome"}).String()
	h.start(r1TurnReport())
	first := h.next(t)
	first.reply <- r1TurnReply{err: &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Name: "madeuptail0123.invalid", Err: "no such host", IsNotFound: true}}}
	last := h.next(t)
	last.answer(http.StatusBadRequest, "unstructured refusal "+testBootToken)
	h.ended(t)
	for _, credential := range []string{"madeuphead", "madeuptail", testBootToken} {
		if strings.Contains(h.logged.String(), credential) {
			t.Errorf("retry log exposes %q: %s", credential, h.logged.String())
		}
	}
}

func TestR1TurnReportLifecycleCancellation(t *testing.T) {
	for _, where := range []string{"before first request", "headers", "body", "backoff"} {
		t.Run(where, func(t *testing.T) {
			h := newR1TurnWait(t)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			t.Cleanup(cancel)
			h.reports.ctx = ctx
			if where == "before first request" {
				cancel()
				h.start(r1TurnReport())
				h.ended(t)
				return
			}
			h.start(r1TurnReport())
			attempt := h.next(t)
			switch where {
			case "body":
				started := make(chan struct{})
				attempt.reply <- r1TurnReply{status: http.StatusOK, body: &r1TurnHeldBody{ctx: attempt.request.Context(), started: started}}
				testwait.Receive(t, "the response body read", started)
			case "backoff":
				attempt.answer(http.StatusServiceUnavailable, `<html>proxy unavailable</html>`)
				for {
					timer := testwait.Receive(t, "the retry backoff", h.clock.armed)
					if timer.delay < 5*time.Minute {
						break
					}
				}
			}
			cancel()
			h.ended(t)
			testwait.Receive(t, "the bridge cancellation to end its report request", attempt.request.Context().Done())
		})
	}
}

func r1WaitRecords(t *testing.T, logged string) []daemonWaitRecord {
	t.Helper()
	var records []daemonWaitRecord
	for _, line := range strings.Split(logged, "\n") {
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var record daemonWaitRecord
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		if record.Event == "daemon_wait" {
			records = append(records, record)
		}
	}
	return records
}

func TestR1TurnReportWaitRecords(t *testing.T) {
	seen := make(map[string]bool)
	for _, outcome := range []string{"success", "refused", "failed", "expired", "cancelled"} {
		t.Run(outcome, func(t *testing.T) {
			h := newR1TurnWait(t)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			t.Cleanup(cancel)
			h.reports.ctx = ctx
			h.reports.claimToken = "legion-acme-acme-1-tester"
			h.reports.sessionID = "session-original"
			h.start(r1TurnReport())
			first := h.next(t)
			h.clock.Advance(100 * time.Millisecond)
			first.answer(http.StatusServiceUnavailable, "private proxy body "+testBootToken)
			last := h.next(t)
			h.clock.Advance(200 * time.Millisecond)
			switch outcome {
			case "success":
				last.answer(http.StatusOK, `{"refused_run":0,"failed":false}`)
			case "refused":
				last.answer(http.StatusConflict, `{"error":"private refusal body","code":"ALREADY_RECORDED"}`)
			case "failed":
				last.answer(http.StatusOK, "invalid private response")
			case "expired":
				h.clock.Set(time.Unix(0, 0).Add(time.Hour))
			case "cancelled":
				cancel()
			}
			h.ended(t)
			records := r1WaitRecords(t, h.logged.String())
			if len(records) != 2 {
				t.Fatalf("wait records = %+v, want a start and end", records)
			}
			start, end := records[0], records[1]
			if start.Phase != "start" || start.Outcome != "waiting" || start.AtMS != 0 || start.ElapsedDaemonWaitMS != 0 ||
				end.Phase != "end" || end.Outcome != outcome || end.WaitID != start.WaitID || end.ProducerID != start.ProducerID {
				t.Fatalf("unpaired wait: %+v / %+v", start, end)
			}
			if seen[start.WaitID] {
				t.Errorf("wait id %q was reused within this process", start.WaitID)
			}
			seen[start.WaitID] = true
			wantElapsed := int64(800)
			if outcome == "expired" {
				wantElapsed = time.Hour.Milliseconds()
			}
			if end.AtMS != wantElapsed || end.ElapsedDaemonWaitMS != wantElapsed {
				t.Errorf("end = %+v, want %d ms on the injected clock", end, wantElapsed)
			}
			for _, record := range records {
				if record.Version != 1 || record.Producer != "go-turn-report" || record.ProducerID == "" || record.WaitID == "" ||
					record.ClaimToken != "legion-acme-acme-1-tester" || record.SessionID != "session-original" ||
					record.Generation != 4 || record.Operation != "claims/turn-outcome" {
					t.Errorf("wait identity = %+v", record)
				}
			}
			encoded, err := json.Marshal(records)
			if err != nil {
				t.Fatal(err)
			}
			for _, private := range []string{"private", testBootToken, "ALREADY_RECORDED", "http:"} {
				if strings.Contains(string(encoded), private) {
					t.Errorf("wait records contain %q: %s", private, encoded)
				}
			}
		})
	}
}

func TestR1TurnReportWaitRecordsRetainStreamSession(t *testing.T) {
	h := newR1TurnWait(t)
	h.reports.claimToken = "legion-acme-acme-1-tester"
	b := &bridge{reports: h.reports, seeding: true}
	b.fromClaude([]byte(`{"type":"system","subtype":"init","session_id":"fresh-session"}`))
	h.reports.turnEnded(0, "", 0, true)
	first := h.next(t)
	b.fromClaude([]byte(`{"type":"system","subtype":"init","session_id":"replacement-session"}`))
	first.answer(http.StatusServiceUnavailable, "proxy unavailable")
	last := h.next(t)
	last.answer(http.StatusOK, `{}`)
	h.reports.stop()
	records := r1WaitRecords(t, h.logged.String())
	if len(records) != 2 {
		t.Fatalf("wait records = %+v, want a start and end", records)
	}
	for _, record := range records {
		if record.SessionID != "fresh-session" {
			t.Errorf("old report used session %q, want the stream's original fresh-session", record.SessionID)
		}
	}
	if h.reports.sessionID != "replacement-session" {
		t.Fatalf("next report session = %q", h.reports.sessionID)
	}
}

func TestR1TurnReportHealthyCallHasNoWaitRecords(t *testing.T) {
	h := newR1TurnWait(t)
	h.reports.claimToken = "legion-acme-acme-1-tester"
	h.reports.sessionID = "session-healthy"
	h.start(r1TurnReport())
	h.next(t).answer(http.StatusOK, `{}`)
	h.ended(t)
	if records := r1WaitRecords(t, h.logged.String()); len(records) != 0 {
		t.Errorf("healthy report emitted outage records: %+v", records)
	}
}

func TestR1TurnReportCancelledFirstAttemptHasWaitRecords(t *testing.T) {
	h := newR1TurnWait(t)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	h.reports.ctx = ctx
	h.reports.claimToken = "legion-acme-acme-1-tester"
	h.reports.sessionID = "session-cancelled"
	h.start(r1TurnReport())
	h.next(t)
	h.clock.Advance(100 * time.Millisecond)
	cancel()
	h.ended(t)
	records := r1WaitRecords(t, h.logged.String())
	if len(records) != 2 || records[0].Phase != "start" || records[1].Phase != "end" ||
		records[1].Outcome != "cancelled" || records[1].ElapsedDaemonWaitMS != 100 {
		t.Errorf("cancelled first attempt records = %+v", records)
	}
}

func TestR1TurnReportMissingIdentityDoesNotInventWaitIdentity(t *testing.T) {
	h := newR1TurnWait(t)
	h.start(r1TurnReport())
	h.next(t).answer(http.StatusServiceUnavailable, "proxy unavailable")
	h.next(t).answer(http.StatusOK, `{}`)
	h.ended(t)
	if records := r1WaitRecords(t, h.logged.String()); len(records) != 0 {
		t.Errorf("missing identity produced correlated records: %+v", records)
	}
	if strings.Contains(h.logged.String(), testBootToken) {
		t.Error("the authentication token was used as observation identity")
	}
}
