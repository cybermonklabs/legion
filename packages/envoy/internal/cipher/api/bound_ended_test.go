package api_test

import (
	"context"
	"crypto/ecdsa"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// testRequestBound stands in for cmd/cipherd's requestDeadline (wire.RequestDeadline, 45 s), so a
// request reaches the broker's own bound in a test's time.
const testRequestBound = time.Second

// boundedURL serves ts's handler behind a bound on each request's own context, as cmd/cipherd's
// withRequestDeadline wraps answer.Middleware: the handler's context ends with
// context.DeadlineExceeded when the bound passes, while the caller still waits for the answer.
func (ts *testServer) boundedURL(t *testing.T, bound time.Duration) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), bound)
		defer cancel()
		ts.handler.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// boundCall sends method path to base with header and waits for the answer, which the bound
// makes the broker write while the caller still waits.
func boundCall(t *testing.T, base, method, path string, header http.Header) int {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), method, base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header = header
	resp, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v; want the broker's answer, since the caller still waits", method, path, err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// outcomesCounted is every outcome broker_answers_total counts for callerClass, with its count.
func (ts *testServer) outcomesCounted(t *testing.T, callerClass string) map[string]string {
	t.Helper()
	w := httptest.NewRecorder()
	ts.registry.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	got := map[string]string{}
	for line := range strings.Lines(w.Body.String()) {
		if !strings.HasPrefix(line, "broker_answers_total{") || !strings.Contains(line, `caller_class="`+callerClass+`"`) {
			continue
		}
		labels, count, _ := strings.Cut(strings.TrimSpace(line), "} ")
		for _, outcome := range []string{"cancelled", "failed"} {
			if strings.Contains(labels, `outcome="`+outcome+`"`) {
				got[outcome] = count
			}
		}
	}
	return got
}

// TestARequestThatPassesTheBrokersBoundIsAFailure: a request whose
// own bound passed while the store or the upstream had not answered ended with
// context.DeadlineExceeded, which is a store or an upstream too slow to answer, not a caller that
// went away. It keeps its failure line at ERROR and is counted failed, never cancelled: a store
// that stalls on every request must leave a line for each. TestAReleaseWhoseRequestEndedIsNoFailure
// and TestAPendingListWhoseRequestEndedIsNoFailure hold the other ending, a caller that went away
// (context.Canceled), to no line and cancelled.
func TestARequestThatPassesTheBrokersBoundIsAFailure(t *testing.T) {
	// Not parallel: each row captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
	for _, row := range []struct {
		name string
		// line is a word of the failure line the row must write once.
		line        string
		callerClass string
		// call sets ts up so the row's request waits until its context ends, sends it through the
		// bounded server, and answers the status the caller read.
		call func(t *testing.T, ts *testServer, bounded string) int
	}{
		{"a release whose read of the stored value outlasts the bound", "read grant values", "session", func(t *testing.T, ts *testServer, bounded string) int {
			enrollmentID, key, grantID := ts.automaticGrant(t, "WORKER_TOKEN")
			ts.machine.Secrets = heldReads{Reader: ts.machine.Secrets, entered: make(chan struct{}, 1)}
			return boundRelease(t, ts, bounded, key, enrollmentID, grantID)
		}},
		{"a release whose mint outlasts the bound", requests.MintFailedMessage, "session", func(t *testing.T, ts *testServer, bounded string) int {
			ts.Secrets.Put(policytest.TypeSecret("HELD_LOGIN", testApprover, policy.TierAgent, policy.TypeGoogleLogin, heldLoginValue))
			if status, body := ts.sessionReread(t, "HELD_LOGIN"); status != http.StatusOK {
				t.Fatalf("reread HELD_LOGIN = %d %s", status, body)
			}
			enrollmentID, key, grantID := ts.automaticGrant(t, "HELD_LOGIN")
			ts.machine.Minters = map[string]requests.Minter{
				policy.TypeGoogleLogin: func(ctx context.Context, _ secrets.MintRequest) (secrets.Minted, error) {
					<-ctx.Done()
					return secrets.Minted{}, fmt.Errorf("%w: Google did not answer before the request's bound", secrets.ErrMintUpstream)
				},
			}
			return boundRelease(t, ts, bounded, key, enrollmentID, grantID)
		}},
		{"a read of the pending list that outlasts the bound", "list pending requests", "account", func(t *testing.T, ts *testServer, bounded string) int {
			holder, release := ts.lockHeld(t, "credential_requests")
			defer release()
			answered := make(chan int, 1)
			go func() {
				answered <- boundCall(t, bounded, http.MethodGet, "/v1/pending?approver="+testApprover, http.Header{"Authorization": {"Bearer " + ts.uiToken}})
			}()
			storetest.AwaitLockWaiters(t, ts.Store.Pool, holder, 1)
			return testwait.Receive(t, "the answer of the bounded pending-list read", answered)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
			capture := &logtest.Recorder{}
			logtest.SetDefault(t, capture)
			ts := newTestServerWith(t, func(*api.Deps) {})
			status := row.call(t, ts, ts.boundedURL(t, testRequestBound))
			if status < 500 {
				t.Fatalf("the request that outlasted the bound was answered %d, want a 5xx", status)
			}
			if lines := errorLines(capture, row.line); len(lines) != 1 {
				t.Fatalf("the request that outlasted the broker's own bound logged %q at ERROR, want one %q failure line: a stalled store or upstream must leave a line", lines, row.line)
			}
			if got := ts.outcomesCounted(t, row.callerClass); got["failed"] != "1" || got["cancelled"] != "" {
				t.Fatalf("broker_answers_total for caller_class %q counted %v, want one failed and none cancelled", row.callerClass, got)
			}
		})
	}
}

// boundRelease sends the session's POST /v1/grants/{grantID}/values through bounded, its proof
// signed for ts's own URL, which the broker reads as its public URL.
func boundRelease(t *testing.T, ts *testServer, bounded string, key *ecdsa.PrivateKey, enrollmentID, grantID string) int {
	t.Helper()
	path := "/v1/grants/" + grantID + "/values"
	p, err := proof.Sign(key, enrollmentID, http.MethodPost, ts.URL+path, time.Now())
	if err != nil {
		t.Fatalf("proof.Sign: %v", err)
	}
	return boundCall(t, bounded, http.MethodPost, path, http.Header{"Proof": {p}})
}
