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
	"github.com/sjawhar/envoy/internal/cipherclient"
	dispatchcipher "github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestARouteStalledPastItsBoundFailsBeforeItsCallerGivesUp: each route the broker bounds below its
// callers' timeouts (bounded, routes_table.go), with its store never answering, answers a caller
// that waits as long as the first of its callers to give up with the broker's own failure: the
// handler's status, its ERROR line written before the caller read the answer, and the answer
// counted failed. A caller that leaves once its request reached the stalled store ends the request
// as context.Canceled: no line, and the answer counted cancelled. Each caller is that caller's own
// client, or an http.Client carrying the timeout constant its client is built with.
//
// The named reverts: take bounded off one of the rows, or take the context.WithTimeout out of
// server.handle, and that row's caller gives up first, its request ending as the caller's leaving
// with no line.
func TestARouteStalledPastItsBoundFailsBeforeItsCallerGivesUp(t *testing.T) {
	// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	// Each row waits out a bound of real time, wire.ReleaseDeadline the longest, and reads only its
	// own route's line from the one capture, so the rows run at once, each on a goroutine of its
	// own rather than under t.Parallel, whose -parallel cap would run them in turn on a runner of
	// few CPUs: the package then waits out the longest bound once.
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

// stalledCall is one bounded route on a test server of its own, whose store never answers a
// request of the route before that request's context ends.
type stalledCall struct {
	what string
	ts   *testServer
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

// check sends the route's request twice: once from a caller that leaves as soon as its request
// reached the stalled store, which must write no line and be counted cancelled, and once from the
// caller that gives up first, waiting out its own timeout, which must be answered the route's
// failure, with its line, and be counted failed.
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

	started := time.Now()
	status, err := c.send(testwait.Context(t))
	if err != nil {
		t.Fatalf("%s: its caller gave up after %s (%v) before the broker answered, want the route's bound to end the stalled store first, as the broker's failure", c.what, time.Since(started).Round(time.Millisecond), err)
	}
	if status != c.status {
		t.Fatalf("%s whose store outlasted the route's bound was answered %d, want %d", c.what, status, c.status)
	}
	if found := errorLines(capture, c.line); len(found) != lines+1 {
		t.Fatalf("%s whose store outlasted the route's bound wrote %q by the time its caller read the answer, want one %q line", c.what, found[lines:], c.line)
	}
	got = testwait.Until(t, c.what+" its caller waited on to be counted", func() (endedOutcomes, bool) {
		now := c.ts.endedOutcomes(t)
		return now, now.failed > before.failed
	})
	if got.failed != before.failed+1 || got.cancelled != before.cancelled+1 {
		t.Fatalf("%s whose store outlasted the route's bound is counted %+v after %+v, want one more failed", c.what, got, before)
	}
	t.Logf("%s: the caller that waited read %d after %s", c.what, status, time.Since(started).Round(time.Millisecond))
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
	ts := newTestServerWith(t, func(*api.Deps) {})
	enrollmentID, key, grantID := ts.automaticGrant(t, "WORKER_TOKEN")
	entered := make(chan struct{}, 4)
	ts.machine.Secrets = heldReads{Reader: ts.machine.Secrets, entered: entered}
	path := "/v1/grants/" + grantID + "/values"
	client := &http.Client{Timeout: goClientTimeout()}
	return stalledCall{
		what: "POST /v1/grants/{id}/values", ts: ts, line: "broker: read grant values failed", status: http.StatusInternalServerError,
		send: func(ctx context.Context) (int, error) {
			p, err := proof.Sign(key, enrollmentID, http.MethodPost, ts.URL+path, time.Now())
			if err != nil {
				return 0, err
			}
			return sendOn(ctx, client, http.MethodPost, ts.URL+path, http.Header{"Proof": {p}}, "")
		},
		reached: func(t *testing.T) { testwait.Receive(t, "the release to reach its read of the stored value", entered) },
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
	entered := make(chan struct{}, 4)
	ts := newTestServerWith(t, func(d *api.Deps) {
		cur, err := policy.NewCurrent(t.Context(), policytest.Loader(heldDescribes{stallingDescriber{Store: memory.New()}, entered}), time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		d.Policy = cur
		d.RereadOverallLimit = &rereadsFreely
	})
	enrollmentID, key := ts.newSessionEnrollment(t, "rereader-"+uuid.NewString(), ciphertest.RereaderOperator)
	path := "/v1/secrets/NEW_KEY/reread"
	client := &http.Client{Timeout: goClientTimeout()}
	return stalledCall{
		what: "POST /v1/secrets/{name}/reread", ts: ts, line: "broker: reread secret failed", status: http.StatusInternalServerError,
		send: func(ctx context.Context) (int, error) {
			p, err := proof.Sign(key, enrollmentID, http.MethodPost, ts.URL+path, time.Now())
			if err != nil {
				return 0, err
			}
			return sendOn(ctx, client, http.MethodPost, ts.URL+path, http.Header{"Proof": {p}}, "")
		},
		reached: func(t *testing.T) { testwait.Receive(t, "the reread to reach its Describe", entered) },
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

// stalledPendingList is GET /v1/pending, as Dispatch's client asks for it, with the
// credential_requests table locked for the row's whole run.
func stalledPendingList(t *testing.T) stalledCall {
	ts := newTestServerWith(t, func(*api.Deps) {})
	holder, _ := ts.lockHeld(t, "credential_requests")
	dispatch := ts.dispatchClient(t)
	return stalledCall{
		what: "GET /v1/pending", ts: ts, line: "broker: list pending requests failed", status: http.StatusInternalServerError,
		send: func(ctx context.Context) (int, error) {
			_, err := dispatch.Pending(ctx, testApprover)
			return dispatchStatus(err)
		},
		reached: func(t *testing.T) { storetest.AwaitLockWaiters(t, ts.Store.Pool, holder, 1) },
	}
}

// stalledGrantRevoke is POST /v1/grants/{id}/revoke-by-approver of a live grant, as Dispatch's
// client relays it, with the grants table locked for the row's whole run.
func stalledGrantRevoke(t *testing.T) stalledCall {
	ts := newTestServerWith(t, func(*api.Deps) {})
	_, _, grantID := ts.automaticGrant(t, "WORKER_TOKEN")
	holder, _ := ts.lockHeld(t, "grants")
	dispatch := ts.dispatchClient(t)
	return stalledCall{
		what: "POST /v1/grants/{id}/revoke-by-approver", ts: ts, line: "broker: revoke grant failed", status: http.StatusInternalServerError,
		send: func(ctx context.Context) (int, error) {
			_, err := dispatch.RevokeByApprover(ctx, grantID, testApprover)
			return dispatchStatus(err)
		},
		reached: func(t *testing.T) { storetest.AwaitLockWaiters(t, ts.Store.Pool, holder, 1) },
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
	ts := newTestServerWith(t, func(*api.Deps) {})
	form := signedDeviceForm(t, ts).Encode()
	holder, _ := ts.lockHeld(t, "oauth_device_codes")
	client := &http.Client{Timeout: oauthCallerTimeout()}
	return stalledCall{
		what: "POST /v1/oauth/device_authorization", ts: ts, line: "broker: OAuth request failed", status: http.StatusInternalServerError,
		send: func(ctx context.Context) (int, error) {
			return sendOn(ctx, client, http.MethodPost, ts.URL+"/v1/oauth/device_authorization", formHeader, form)
		},
		reached: func(t *testing.T) { storetest.AwaitLockWaiters(t, ts.Store.Pool, holder, 1) },
	}
}

// stalledTokenRequest is POST /v1/oauth/token polling a device code a machine login opened, with
// the machine's DPoP proof, and with the oauth_device_codes table, which the grant reads its code
// from, locked for the row's whole run.
func stalledTokenRequest(t *testing.T) stalledCall {
	ts := newTestServerWith(t, func(*api.Deps) {})
	key := newSigningKey(t)
	status, body := ts.deviceLogin(t, key, testApprover, "example-host-devbox", "")
	code, _ := body["device_code"].(string)
	if status != http.StatusOK || code == "" {
		t.Fatalf("POST /v1/oauth/device_authorization = %d %v, want 200 and a device code", status, body)
	}
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "device_code": {code}, "client_id": {oauthwire.ClientID}}.Encode()
	holder, _ := ts.lockHeld(t, "oauth_device_codes")
	client := &http.Client{Timeout: oauthCallerTimeout(), Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	return stalledCall{
		what: "POST /v1/oauth/token", ts: ts, line: "broker: OAuth request failed", status: http.StatusInternalServerError,
		send: func(ctx context.Context) (int, error) {
			return sendOn(ctx, client, http.MethodPost, ts.URL+"/v1/oauth/token", formHeader, form)
		},
		reached: func(t *testing.T) { storetest.AwaitLockWaiters(t, ts.Store.Pool, holder, 1) },
	}
}

// stalledOAuthRevocation is POST /v1/oauth/revoke of a token hinted as an access token, as the
// listed caller, with the oauth_access_tokens table, which the revocation looks such a token up in
// first, locked for the row's whole run.
func stalledOAuthRevocation(t *testing.T) stalledCall {
	ts := newTestServerWith(t, func(*api.Deps) {})
	holder, _ := ts.lockHeld(t, "oauth_access_tokens")
	header := formHeader.Clone()
	header.Set("Authorization", "Bearer "+ts.uiToken)
	form := url.Values{"token": {"not-a-live-token"}, "token_type_hint": {"access_token"}, "client_id": {oauthwire.ClientID}}.Encode()
	client := &http.Client{Timeout: oauthCallerTimeout()}
	return stalledCall{
		what: "POST /v1/oauth/revoke", ts: ts, line: "broker: OAuth revocation failed", status: http.StatusInternalServerError,
		send: func(ctx context.Context) (int, error) {
			return sendOn(ctx, client, http.MethodPost, ts.URL+"/v1/oauth/revoke", header, form)
		},
		reached: func(t *testing.T) { storetest.AwaitLockWaiters(t, ts.Store.Pool, holder, 1) },
	}
}
