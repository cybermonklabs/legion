package api_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/leasetime"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	dispatchcipher "github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
)

// callerMargin is how far below the timeout of each of its callers a bounded route must end,
// matching boundMargin in route_bounds_test.go.
const callerMargin = time.Second

// TestARouteStalledPastItsBoundFailsBeforeItsCallerGivesUp: each route the broker bounds below its
// callers' timeouts (bounded, routes_table.go), with its store never answering, runs on an
// armedClock (clocktest.Fake) of its own. A caller that leaves once its request reached the
// stalled store ends the request as context.Canceled: no line, the answer counted cancelled, and
// the route's bound disarmed on return. For a caller that waits as long as the first of its
// callers to give up — that caller's own client, or an http.Client carrying the timeout constant
// its client is built with — the row verifies that the exact bound was armed on the fake clock
// and that bound + callerMargin <= callerTimeout, advances the fake clock past the bound, and
// holds the caller to the rest of its timeout on the wall clock (holdCallersTimeout). The broker
// must answer with its own failure before the caller gives up: the handler's status, its ERROR
// line written before the caller read the answer, the answer counted failed, and the bound
// disarmed.
//
// The named reverts: take bounded off one of the rows, or take the WithTimeout out of
// server.handle, and nothing is armed on the fake clock when the request reaches the stalled
// store, so that row fails at once naming the missing arm.
//
// Wiring assumption: each row's server sets no Deps.Hold, no Machine.Projects, and no minter
// through mintCall, so no read under the bound takes a reserve off ctx.Deadline() (a
// clocktest.Fake deadline context reports its parent's deadline, never its own). A row that wires
// one of those keeps the real clock or reads its deadline from the server's clock.
func TestARouteStalledPastItsBoundFailsBeforeItsCallerGivesUp(t *testing.T) {
	// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	// Each row builds a test server and Postgres database of its own and reads only its own
	// route's line from the one capture, so the rows fan out on goroutines of their own rather
	// than under t.Parallel, whose -parallel cap would run them in turn on a runner of few CPUs.
	var rows sync.WaitGroup
	for _, row := range []struct {
		name string
		// calls are the row's stalled routes, each on a test server of its own, checked in turn.
		calls func(t *testing.T) []stalledCall
	}{
		{"a release whose store does not answer", func(t *testing.T) []stalledCall { return []stalledCall{stalledRelease(t)} }},
		{"a session's reread whose store does not answer", func(t *testing.T) []stalledCall { return []stalledCall{stalledReread(t)} }},
		{"a read of the pending list whose store does not answer", func(t *testing.T) []stalledCall { return []stalledCall{stalledPendingList(t)} }},
		{"a grant's revoke whose store does not answer", func(t *testing.T) []stalledCall { return []stalledCall{stalledGrantRevoke(t)} }},
		// The two share their line, so one row checks the one and then the other.
		{"a device authorization and a token request whose store does not answer", func(t *testing.T) []stalledCall {
			return []stalledCall{stalledDeviceAuthorization(t), stalledTokenRequest(t)}
		}},
		{"a token revocation whose store does not answer", func(t *testing.T) []stalledCall { return []stalledCall{stalledOAuthRevocation(t)} }},
	} {
		rows.Go(func() {
			t.Run(row.name, func(t *testing.T) {
				for _, call := range row.calls(t) {
					call.check(t, capture)
				}
			})
		})
	}
	rows.Wait()
}

// stallProbe tracks whether a channel-backed stall point (heldReads, heldDescribes) has been
// entered, supporting both a blocking wait (reached) and a non-blocking poll (stalled) and a
// reset between the two halves of stalledCall.check.
type stallProbe struct {
	entered chan struct{}
	hit     bool
}

func newStallProbe() *stallProbe {
	return &stallProbe{entered: make(chan struct{}, 4)}
}

func (p *stallProbe) stalled() bool {
	if p.hit {
		return true
	}
	select {
	case <-p.entered:
		p.hit = true
		return true
	default:
		return false
	}
}

func (p *stallProbe) reached(t *testing.T, what string) {
	t.Helper()
	if p.hit {
		return
	}
	testwait.Receive(t, what, p.entered)
	p.hit = true
}

func (p *stallProbe) reset() {
	p.hit = false
	for {
		select {
		case <-p.entered:
		default:
			return
		}
	}
}

// stalledCall is one bounded route on a test server of its own, whose store never answers a
// request of the route before that request's context ends.
type stalledCall struct {
	what          string
	ts            *testServer
	clk           *armedClock
	bound         time.Duration
	callerTimeout time.Duration
	transport     *startedTransport
	// line is the ERROR line the route writes for a request the broker's bound ended, which no
	// other row's route writes.
	line string
	// status is the answer the route writes for such a request.
	status int
	// send sends one request of the route on ctx through the client of the caller that gives up
	// first, and answers the status that client read, or the error it ended with. It runs off the
	// test goroutine, so it calls no method of t.
	send func(ctx context.Context) (int, error)
	// reached waits until a request send made has reached the stalled store.
	reached func(t *testing.T)
	// stalled reports without blocking whether a request send made has reached the stalled store.
	stalled func() bool
	// resetProbe clears any channel-backed stall probe state between the two halves.
	resetProbe func()
	// settled, for lock-backed rows, waits until the first half's Postgres backend is no longer
	// waiting behind the held table lock.
	settled func(t *testing.T)
}

// endedOutcomes is how many of a server's answers broker_answers_total counts cancelled and
// failed, over every code and caller class: each row's server answers nothing else of either
// outcome.
type endedOutcomes struct{ cancelled, failed int }

func (ts *testServer) endedOutcomes(t *testing.T) endedOutcomes {
	t.Helper()
	w := httptest.NewRecorder()
	ts.registry.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	var got endedOutcomes
	for line := range strings.Lines(w.Body.String()) {
		sample, ok := strings.CutPrefix(strings.TrimSpace(line), "broker_answers_total{")
		if !ok {
			continue
		}
		labels, value, _ := strings.Cut(sample, "} ")
		n, err := strconv.Atoi(value)
		if err != nil {
			t.Fatalf("broker_answers_total{%s} is no count: %q", labels, value)
		}
		switch {
		case strings.Contains(labels, `outcome="cancelled"`):
			got.cancelled += n
		case strings.Contains(labels, `outcome="failed"`):
			got.failed += n
		}
	}
	return got
}

// stalledAnswer is what the second half's send goroutine read: the status and error send returned,
// plus the count of matching ERROR lines captured at the instant send returned (before any later
// log record could arrive).
type stalledAnswer struct {
	status int
	err    error
	lines  int
}

// check sends the route's request twice: once from a caller that leaves as soon as its request
// reached the stalled store, which must write no line, be counted cancelled, and disarm the
// route's bound; and once from the caller that gives up first, verifying the exact armed bound on
// the fake clock, advancing past it while holding the caller to the rest of its timeout on the
// wall clock, and checking that the broker answers its failure, with its line, and counts it
// failed.
func (c stalledCall) check(t *testing.T, capture *logtest.Recorder) {
	t.Helper()
	lines := len(errorLines(capture, c.line))
	before := c.ts.endedOutcomes(t)

	ctx, leave := context.WithCancel(testwait.Context(t))
	defer leave()
	left := make(chan error, 1)
	go func() {
		_, err := c.send(ctx)
		left <- err
	}()
	c.reached(t)
	leave()
	if err := testwait.Receive(t, c.what+" whose caller left to end", left); err == nil {
		t.Fatalf("%s was answered before its caller left, want it still waiting on the stalled store", c.what)
	}
	// The answer is counted once its handler returns, after its caller stopped waiting: wait for
	// it under either outcome, so one counted failed fails here at once.
	got := testwait.Until(t, c.what+" whose caller left to be counted", func() (endedOutcomes, bool) {
		now := c.ts.endedOutcomes(t)
		return now, now.cancelled+now.failed > before.cancelled+before.failed
	})
	if got.cancelled != before.cancelled+1 || got.failed != before.failed {
		t.Fatalf("%s whose caller left is counted %+v after %+v, want one more cancelled and no more failed", c.what, got, before)
	}
	if found := errorLines(capture, c.line); len(found) != lines {
		t.Fatalf("%s whose caller left wrote %q, want no %q line: a caller's leaving is no failure of the broker", c.what, found[lines:], c.line)
	}
	if armed := c.clk.Armed(); len(armed) != 0 {
		t.Fatalf("%s whose caller left left %d timer(s) armed on the server clock (%v), want 0", c.what, len(armed), armed)
	}

	if c.resetProbe != nil {
		c.resetProbe()
	}
	if c.settled != nil {
		c.settled(t)
	}
	c.clk.resetArm()
	c.transport.reset()
	start := c.clk.Now()

	waitCtx, giveUp := context.WithCancel(testwait.Context(t))
	defer giveUp()
	answered := make(chan stalledAnswer, 1)
	go func() {
		status, err := c.send(waitCtx)
		lineCount := len(errorLines(capture, c.line))
		answered <- stalledAnswer{status: status, err: err, lines: lineCount}
	}()

	var early *stalledAnswer
	testwait.Until(t, c.what+" to arm its bound, reach its stall, or answer", func() (struct{}, bool) {
		select {
		case res := <-answered:
			early = &res
			return struct{}{}, true
		default:
		}
		if len(c.clk.Armed()) > 0 || c.stalled() {
			return struct{}{}, true
		}
		return struct{}{}, false
	})
	if early != nil {
		t.Fatalf("%s answered before reaching its stall: status=%d err=%v", c.what, early.status, early.err)
	}

	testwait.Until(t, c.what+" to reach its stall or answer", func() (struct{}, bool) {
		select {
		case res := <-answered:
			early = &res
			return struct{}{}, true
		default:
		}
		return struct{}{}, c.stalled()
	})
	if early != nil {
		t.Fatalf("%s answered before reaching its stall: status=%d err=%v", c.what, early.status, early.err)
	}

	wantDeadline := start.Add(c.bound)
	armed := c.clk.Armed()
	if len(armed) != 1 || !armed[0].Equal(wantDeadline) {
		t.Fatalf("%s armed %v on the server clock at its stall, want one bound at %s (bound=%s from %s)",
			c.what, armed, wantDeadline.Format(time.RFC3339Nano), c.bound, start.Format(time.RFC3339Nano))
	}
	if c.bound+callerMargin > c.callerTimeout {
		t.Fatalf("%s bound %s + margin %s exceeds caller timeout %s", c.what, c.bound, callerMargin, c.callerTimeout)
	}
	select {
	case res := <-answered:
		t.Fatalf("%s answered before the server clock moved past its bound: status=%d err=%v", c.what, res.status, res.err)
	default:
	}

	reqStart, reqDeadline, hasDeadline, ok := c.transport.started()
	if !ok || !hasDeadline {
		t.Fatalf("%s transport recorded started=%v hasDeadline=%v, want both true", c.what, ok, hasDeadline)
	}
	armAt, armOK := c.clk.armWall()
	if !armOK {
		t.Fatalf("%s armedClock recorded no WithTimeout arm wall instant", c.what)
	}
	if dl, dlOK := c.clk.armDeadline(); !dlOK || !dl.Equal(wantDeadline) {
		t.Fatalf("%s armedClock recorded deadline %s (ok=%v), want %s", c.what, dl.Format(time.RFC3339Nano), dlOK, wantDeadline.Format(time.RFC3339Nano))
	}

	budget := newCallersTimeout(t, c.what, reqStart, reqDeadline, giveUp)
	budget.passBound(c.clk.Fake, c.bound, armAt)

	res := testwait.Receive(t, c.what+" to answer after its route bound passed", answered)
	if res.err != nil {
		t.Fatalf("%s: its caller gave up (%v) before the broker answered, want the route's bound to end the stalled store first, as the broker's failure", c.what, res.err)
	}
	if res.status != c.status {
		t.Fatalf("%s whose store outlasted the route's bound was answered %d, want %d", c.what, res.status, c.status)
	}
	if res.lines != lines+1 {
		found := errorLines(capture, c.line)
		t.Fatalf("%s whose store outlasted the route's bound had %d %q lines by the time its caller read the answer (want %d; current lines %q)",
			c.what, res.lines, c.line, lines+1, found[lines:])
	}
	got = testwait.Until(t, c.what+" its caller waited on to be counted", func() (endedOutcomes, bool) {
		now := c.ts.endedOutcomes(t)
		return now, now.failed > before.failed
	})
	if got.failed != before.failed+1 || got.cancelled != before.cancelled+1 {
		t.Fatalf("%s whose store outlasted the route's bound is counted %+v after %+v, want one more failed", c.what, got, before)
	}
	doneAt, doneOK := c.transport.done()
	if !doneOK {
		t.Fatalf("%s transport recorded no response completion instant", c.what)
	}
	budget.ended(doneAt)
	if armed := c.clk.Armed(); len(armed) != 0 {
		t.Fatalf("%s left %d timer(s) armed on the server clock after answering (%v), want 0", c.what, len(armed), armed)
	}
}

// sendOn sends method target with header and body on ctx through client and answers the status
// the client read, its body read whole, or the error it ended with.
func sendOn(ctx context.Context, client *http.Client, method, target string, header http.Header, body string) (int, error) {
	request, err := http.NewRequestWithContext(ctx, method, target, strings.NewReader(body))
	if err != nil {
		return 0, err
	}
	request.Header = header.Clone()
	resp, err := client.Do(request)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return 0, err
	}
	return resp.StatusCode, nil
}

// goClientTimeout is how long the first of the Go clients to give up waits for the broker: the
// release's and the reread's callers, and with Dispatch's sign-in the OAuth provider's.
func goClientTimeout() time.Duration {
	return min(leasetime.RenewClientTimeout, cipherclient.HTTPClient().Timeout)
}

// stalledRelease is POST /v1/grants/{id}/values with every read of the stored value held until
// the request's context ends (heldReads).
func stalledRelease(t *testing.T) stalledCall {
	clk := newArmedClock(time.Now())
	ts := newTestServerOf(t, "", clk, func(*api.Deps) {})
	enrollmentID, key, grantID := ts.automaticGrant(t, "WORKER_TOKEN")
	probe := newStallProbe()
	ts.machine.Secrets = heldReads{Reader: ts.machine.Secrets, entered: probe.entered}
	path := "/v1/grants/" + grantID + "/values"
	tr := newStartedTransport(nil)
	client := &http.Client{Timeout: goClientTimeout(), Transport: tr}
	return stalledCall{
		what: "POST /v1/grants/{id}/values", ts: ts, clk: clk, bound: wire.ReleaseDeadline, callerTimeout: goClientTimeout(), transport: tr,
		line: "broker: read grant values failed", status: http.StatusInternalServerError,
		send: func(ctx context.Context) (int, error) {
			p, err := proof.Sign(key, enrollmentID, http.MethodPost, ts.URL+path, time.Now())
			if err != nil {
				return 0, err
			}
			return sendOn(ctx, client, http.MethodPost, ts.URL+path, http.Header{"Proof": {p}}, "")
		},
		reached:    func(t *testing.T) { probe.reached(t, "the release to reach its read of the stored value") },
		stalled:    probe.stalled,
		resetProbe: probe.reset,
	}
}

// heldDescribes is stallingDescriber that says so on entered as each Describe begins.
type heldDescribes struct {
	stallingDescriber
	entered chan<- struct{}
}

func (h heldDescribes) Describe(ctx context.Context, id string, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	h.entered <- struct{}{}
	return h.stallingDescriber.Describe(ctx, id, opts)
}

// stalledReread is a session's POST /v1/secrets/{name}/reread on a policy whose store holds every
// Describe until the request's context ends (heldDescribes).
func stalledReread(t *testing.T) stalledCall {
	clk := newArmedClock(time.Now())
	probe := newStallProbe()
	ts := newTestServerOf(t, "", clk, func(d *api.Deps) {
		cur, err := policy.NewCurrent(t.Context(), policytest.Loader(heldDescribes{stallingDescriber{Store: memory.New()}, probe.entered}), time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		d.Policy = cur
		d.RereadOverallLimit = &rereadsFreely
	})
	enrollmentID, key := ts.newSessionEnrollment(t, "rereader-"+uuid.NewString(), ciphertest.RereaderOperator)
	path := "/v1/secrets/NEW_KEY/reread"
	tr := newStartedTransport(nil)
	client := &http.Client{Timeout: goClientTimeout(), Transport: tr}
	return stalledCall{
		what: "POST /v1/secrets/{name}/reread", ts: ts, clk: clk, bound: wire.ReleaseDeadline, callerTimeout: goClientTimeout(), transport: tr,
		line: "broker: reread secret failed", status: http.StatusInternalServerError,
		send: func(ctx context.Context) (int, error) {
			p, err := proof.Sign(key, enrollmentID, http.MethodPost, ts.URL+path, time.Now())
			if err != nil {
				return 0, err
			}
			return sendOn(ctx, client, http.MethodPost, ts.URL+path, http.Header{"Proof": {p}}, "")
		},
		reached:    func(t *testing.T) { probe.reached(t, "the reread to reach its Describe") },
		stalled:    probe.stalled,
		resetProbe: probe.reset,
	}
}

// dispatchClient is Dispatch's own broker client for ts, with its own window
// (dispatchcipher.CallTimeout), reading the listed caller's token from a file as Dispatch reads
// its projected ServiceAccount token.
func (ts *testServer) dispatchClient(t *testing.T) *dispatchcipher.Client {
	t.Helper()
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(ts.uiToken), 0o600); err != nil {
		t.Fatal(err)
	}
	return dispatchcipher.New(ts.URL, file)
}

// dispatchStatus is the status of the broker's answer a call of Dispatch's client ended with
// err, or err itself for a call the broker did not answer.
func dispatchStatus(err error) (int, error) {
	var refused *dispatchcipher.Error
	switch {
	case err == nil:
		return http.StatusOK, nil
	case errors.As(err, &refused):
		return refused.Status, nil
	}
	return 0, err
}

// awaitNoLockWaiters waits until no Postgres backend is waiting behind holderPID.
func awaitNoLockWaiters(t *testing.T, ts *testServer, holderPID uint32) {
	t.Helper()
	testwait.Until(t, "lock waiters behind holder to clear", func() (struct{}, bool) {
		return struct{}{}, len(storetest.LockWaitersBehind(t, ts.Store.Pool, holderPID)) == 0
	})
}

// stalledPendingList is GET /v1/pending, as Dispatch's client asks for it, with the
// credential_requests table locked for the row's whole run.
func stalledPendingList(t *testing.T) stalledCall {
	clk := newArmedClock(time.Now())
	ts := newTestServerOf(t, "", clk, func(*api.Deps) {})
	holder, _ := ts.lockHeld(t, "credential_requests")
	holderPID := holder.Conn().PgConn().PID()
	dispatch := ts.dispatchClient(t)
	if dispatch.HTTP.Transport != nil {
		t.Fatalf("dispatch.HTTP.Transport = %T, want nil before wrapping with startedTransport", dispatch.HTTP.Transport)
	}
	tr := newStartedTransport(nil)
	dispatch.HTTP.Transport = tr
	return stalledCall{
		what: "GET /v1/pending", ts: ts, clk: clk, bound: wire.RelayedDeadline, callerTimeout: dispatchcipher.CallTimeout, transport: tr,
		line: "broker: list pending requests failed", status: http.StatusInternalServerError,
		send: func(ctx context.Context) (int, error) {
			_, err := dispatch.Pending(ctx, testApprover)
			return dispatchStatus(err)
		},
		reached: func(t *testing.T) { storetest.AwaitLockWaiters(t, ts.Store.Pool, holder, 1) },
		stalled: func() bool { return len(storetest.LockWaitersBehind(t, ts.Store.Pool, holderPID)) >= 1 },
		settled: func(t *testing.T) { awaitNoLockWaiters(t, ts, holderPID) },
	}
}

// stalledGrantRevoke is POST /v1/grants/{id}/revoke-by-approver of a live grant, as Dispatch's
// client relays it, with the grants table locked for the row's whole run.
func stalledGrantRevoke(t *testing.T) stalledCall {
	clk := newArmedClock(time.Now())
	ts := newTestServerOf(t, "", clk, func(*api.Deps) {})
	_, _, grantID := ts.automaticGrant(t, "WORKER_TOKEN")
	holder, _ := ts.lockHeld(t, "grants")
	holderPID := holder.Conn().PgConn().PID()
	dispatch := ts.dispatchClient(t)
	if dispatch.HTTP.Transport != nil {
		t.Fatalf("dispatch.HTTP.Transport = %T, want nil before wrapping with startedTransport", dispatch.HTTP.Transport)
	}
	tr := newStartedTransport(nil)
	dispatch.HTTP.Transport = tr
	return stalledCall{
		what: "POST /v1/grants/{id}/revoke-by-approver", ts: ts, clk: clk, bound: wire.RelayedDeadline, callerTimeout: dispatchcipher.CallTimeout, transport: tr,
		line: "broker: revoke grant failed", status: http.StatusInternalServerError,
		send: func(ctx context.Context) (int, error) {
			_, err := dispatch.RevokeByApprover(ctx, grantID, testApprover)
			return dispatchStatus(err)
		},
		reached: func(t *testing.T) { storetest.AwaitLockWaiters(t, ts.Store.Pool, holder, 1) },
		stalled: func() bool { return len(storetest.LockWaitersBehind(t, ts.Store.Pool, holderPID)) >= 1 },
		settled: func(t *testing.T) { awaitNoLockWaiters(t, ts, holderPID) },
	}
}

// oauthCallerTimeout is how long the first of the OAuth provider's callers to give up waits:
// internal/oidc's TokenTimeout, which bounds each call of Dispatch's sign-in code flow.
func oauthCallerTimeout() time.Duration {
	return min(oidc.TokenTimeout, goClientTimeout())
}

// formHeader is the header of an OAuth request's form body.
var formHeader = http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}

// stalledDeviceAuthorization is POST /v1/oauth/device_authorization with the oauth_device_codes
// table, which the provider writes first, locked for the row's whole run. Neither request reaches
// the device login, so the one signed request object serves both.
func stalledDeviceAuthorization(t *testing.T) stalledCall {
	clk := newArmedClock(time.Now())
	ts := newTestServerOf(t, "", clk, func(*api.Deps) {})
	form := signedDeviceForm(t, ts).Encode()
	holder, _ := ts.lockHeld(t, "oauth_device_codes")
	holderPID := holder.Conn().PgConn().PID()
	tr := newStartedTransport(nil)
	client := &http.Client{Timeout: oauthCallerTimeout(), Transport: tr}
	return stalledCall{
		what: "POST /v1/oauth/device_authorization", ts: ts, clk: clk, bound: wire.OAuthDeadline, callerTimeout: oauthCallerTimeout(), transport: tr,
		line: "broker: OAuth request failed", status: http.StatusInternalServerError,
		send: func(ctx context.Context) (int, error) {
			return sendOn(ctx, client, http.MethodPost, ts.URL+"/v1/oauth/device_authorization", formHeader, form)
		},
		reached: func(t *testing.T) { storetest.AwaitLockWaiters(t, ts.Store.Pool, holder, 1) },
		stalled: func() bool { return len(storetest.LockWaitersBehind(t, ts.Store.Pool, holderPID)) >= 1 },
		settled: func(t *testing.T) { awaitNoLockWaiters(t, ts, holderPID) },
	}
}

// stalledTokenRequest is POST /v1/oauth/token polling a device code a machine login opened, with
// the machine's DPoP proof, and with the oauth_device_codes table, which the grant reads its code
// from, locked for the row's whole run.
func stalledTokenRequest(t *testing.T) stalledCall {
	clk := newArmedClock(time.Now())
	ts := newTestServerOf(t, "", clk, func(*api.Deps) {})
	key := newSigningKey(t)
	status, body := ts.deviceLogin(t, key, testApprover, "example-host-devbox", "")
	code, _ := body["device_code"].(string)
	if status != http.StatusOK || code == "" {
		t.Fatalf("POST /v1/oauth/device_authorization = %d %v, want 200 and a device code", status, body)
	}
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "device_code": {code}, "client_id": {oauthwire.ClientID}}.Encode()
	holder, _ := ts.lockHeld(t, "oauth_device_codes")
	holderPID := holder.Conn().PgConn().PID()
	tr := newStartedTransport(cipherclient.NewDPoPTransport(key, http.DefaultTransport))
	client := &http.Client{Timeout: oauthCallerTimeout(), Transport: tr}
	return stalledCall{
		what: "POST /v1/oauth/token", ts: ts, clk: clk, bound: wire.OAuthDeadline, callerTimeout: oauthCallerTimeout(), transport: tr,
		line: "broker: OAuth request failed", status: http.StatusInternalServerError,
		send: func(ctx context.Context) (int, error) {
			return sendOn(ctx, client, http.MethodPost, ts.URL+"/v1/oauth/token", formHeader, form)
		},
		reached: func(t *testing.T) { storetest.AwaitLockWaiters(t, ts.Store.Pool, holder, 1) },
		stalled: func() bool { return len(storetest.LockWaitersBehind(t, ts.Store.Pool, holderPID)) >= 1 },
		settled: func(t *testing.T) { awaitNoLockWaiters(t, ts, holderPID) },
	}
}

// stalledOAuthRevocation is POST /v1/oauth/revoke of a token hinted as an access token, as the
// listed caller, with the oauth_access_tokens table, which the revocation looks such a token up in
// first, locked for the row's whole run.
func stalledOAuthRevocation(t *testing.T) stalledCall {
	form := url.Values{"token": {"not-a-live-token"}, "token_type_hint": {"access_token"}, "client_id": {oauthwire.ClientID}}.Encode()

	// Hold POST /v1/oauth/revoke's real bound against being mistyped short (e.g. 8 instead of
	// 8*time.Second): on a real-clock server with nothing locked, the same revocation must answer
	// 200.
	realTS := newTestServerWith(t, func(*api.Deps) {})
	realHeader := formHeader.Clone()
	realHeader.Set("Authorization", "Bearer "+realTS.uiToken)
	realClient := &http.Client{Timeout: oauthCallerTimeout()}
	status, err := sendOn(testwait.Context(t), realClient, http.MethodPost, realTS.URL+"/v1/oauth/revoke", realHeader, form)
	if err != nil || status != http.StatusOK {
		t.Fatalf("POST /v1/oauth/revoke on real-clock server = %d (err=%v), want 200", status, err)
	}

	clk := newArmedClock(time.Now())
	ts := newTestServerOf(t, "", clk, func(*api.Deps) {})
	holder, _ := ts.lockHeld(t, "oauth_access_tokens")
	holderPID := holder.Conn().PgConn().PID()
	header := formHeader.Clone()
	header.Set("Authorization", "Bearer "+ts.uiToken)
	tr := newStartedTransport(nil)
	client := &http.Client{Timeout: oauthCallerTimeout(), Transport: tr}
	return stalledCall{
		what: "POST /v1/oauth/revoke", ts: ts, clk: clk, bound: wire.OAuthDeadline, callerTimeout: oauthCallerTimeout(), transport: tr,
		line: "broker: OAuth revocation failed", status: http.StatusInternalServerError,
		send: func(ctx context.Context) (int, error) {
			return sendOn(ctx, client, http.MethodPost, ts.URL+"/v1/oauth/revoke", header, form)
		},
		reached: func(t *testing.T) { storetest.AwaitLockWaiters(t, ts.Store.Pool, holder, 1) },
		stalled: func() bool { return len(storetest.LockWaitersBehind(t, ts.Store.Pool, holderPID)) >= 1 },
		settled: func(t *testing.T) { awaitNoLockWaiters(t, ts, holderPID) },
	}
}

// deadlineRecordingReader wraps a secretstore.Reader to record whether the context passed to Read
// carried a deadline and how much time remained until it, then delegates immediately.
type deadlineRecordingReader struct {
	secretstore.Reader

	mu          sync.Mutex
	hasDeadline bool
	left        time.Duration
}

func (r *deadlineRecordingReader) Read(ctx context.Context, source string, opts secretstore.ReadOptions) (string, error) {
	deadline, ok := ctx.Deadline()
	r.mu.Lock()
	r.hasDeadline = ok
	if ok {
		r.left = time.Until(deadline)
	}
	r.mu.Unlock()
	return r.Reader.Read(ctx, source, opts)
}

// TestABoundedRouteArmsItsBoundOnTheDefaultClock: a server registered without Deps.Clock arms a
// bounded route's timeout on clock.Real(), so the context reaching the route's store carries a
// real deadline within the route's bound.
func TestABoundedRouteArmsItsBoundOnTheDefaultClock(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, func(*api.Deps) {})
	enrollmentID, key, grantID := ts.automaticGrant(t, "WORKER_TOKEN")
	recorder := &deadlineRecordingReader{Reader: ts.machine.Secrets}
	ts.machine.Secrets = recorder

	path := "/v1/grants/" + grantID + "/values"
	p, err := proof.Sign(key, enrollmentID, http.MethodPost, ts.URL+path, time.Now())
	if err != nil {
		t.Fatalf("proof.Sign: %v", err)
	}
	status, err := sendOn(testwait.Context(t), http.DefaultClient, http.MethodPost, ts.URL+path, http.Header{"Proof": {p}}, "")
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	if status != http.StatusOK {
		t.Fatalf("POST %s = %d, want 200", path, status)
	}
	recorder.mu.Lock()
	hasDeadline := recorder.hasDeadline
	left := recorder.left
	recorder.mu.Unlock()
	if !hasDeadline {
		t.Fatalf("POST %s read context had no deadline on default clock, want one within %s", path, wire.ReleaseDeadline)
	}
	if left <= 0 || left > wire.ReleaseDeadline {
		t.Fatalf("POST %s read context had %s left until deadline, want (0, %s]", path, left, wire.ReleaseDeadline)
	}
}
