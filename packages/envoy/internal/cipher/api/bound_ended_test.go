package api_test

import (
	"context"
	"crypto/ecdsa"
	"fmt"
	"io"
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
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// testRequestBound stands in for cmd/cipherd's requestDeadline (wire.RequestDeadline, 45 s), armed
// on a clocktest.Fake so the test moves the request past its bound once it has reached its stall.
const testRequestBound = time.Second

// boundedURL serves ts's handler behind a bound on each request's own context, armed on fake, as
// cmd/cipherd's withRequestDeadline wraps answer.Middleware: the handler's context ends with
// context.DeadlineExceeded when the bound passes on fake, while the caller still waits for the
// answer.
func (ts *testServer) boundedURL(t *testing.T, fake *clocktest.Fake, bound time.Duration) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := fake.WithTimeout(r.Context(), bound)
		defer cancel()
		ts.handler.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// boundAnswer is what a bounded request's caller read: the status, or the error the call ended
// with.
type boundAnswer struct {
	status int
	err    error
}

// boundCall sends method path to base with header on ctx, drains and closes the response body, and
// returns the status or error. It runs off the test goroutine, so it calls no method of t.
func boundCall(ctx context.Context, base, method, path string, header http.Header) (int, error) {
	request, err := http.NewRequestWithContext(ctx, method, base+path, nil)
	if err != nil {
		return 0, err
	}
	request.Header = header.Clone()
	resp, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return 0, err
	}
	return resp.StatusCode, nil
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
		// prepare sets ts up so the row's request waits until its context ends and returns the
		// goroutine-safe send function plus a non-blocking stall probe.
		prepare func(t *testing.T, ts *testServer, bounded string) (send func(ctx context.Context) (int, error), stalled func() bool)
	}{
		{"a release whose read of the stored value outlasts the bound", "read grant values", "session", func(t *testing.T, ts *testServer, bounded string) (func(context.Context) (int, error), func() bool) {
			enrollmentID, key, grantID := ts.automaticGrant(t, "WORKER_TOKEN")
			entered := make(chan struct{}, 1)
			ts.machine.Secrets = heldReads{Reader: ts.machine.Secrets, entered: entered}
			send := boundRelease(t, ts, bounded, key, enrollmentID, grantID)
			hit := false
			stalled := func() bool {
				if hit {
					return true
				}
				select {
				case <-entered:
					hit = true
					return true
				default:
					return false
				}
			}
			return send, stalled
		}},
		{"a release whose mint outlasts the bound", requests.MintFailedMessage, "session", func(t *testing.T, ts *testServer, bounded string) (func(context.Context) (int, error), func() bool) {
			ts.Secrets.Put(policytest.TypeSecret("HELD_LOGIN", testApprover, policy.TierAgent, policy.TypeGoogleLogin, heldLoginValue))
			if status, body := ts.sessionReread(t, "HELD_LOGIN"); status != http.StatusOK {
				t.Fatalf("reread HELD_LOGIN = %d %s", status, body)
			}
			enrollmentID, key, grantID := ts.automaticGrant(t, "HELD_LOGIN")
			entered := make(chan struct{}, 1)
			ts.machine.Minters = map[string]requests.Minter{
				policy.TypeGoogleLogin: func(ctx context.Context, _ secrets.MintRequest) (secrets.Minted, error) {
					entered <- struct{}{}
					<-ctx.Done()
					return secrets.Minted{}, fmt.Errorf("%w: Google did not answer before the request's bound", secrets.ErrMintUpstream)
				},
			}
			send := boundRelease(t, ts, bounded, key, enrollmentID, grantID)
			hit := false
			stalled := func() bool {
				if hit {
					return true
				}
				select {
				case <-entered:
					hit = true
					return true
				default:
					return false
				}
			}
			return send, stalled
		}},
		{"a read of the pending list that outlasts the bound", "list pending requests", "account", func(t *testing.T, ts *testServer, bounded string) (func(context.Context) (int, error), func() bool) {
			holder, _ := ts.lockHeld(t, "credential_requests")
			holderPID := holder.Conn().PgConn().PID()
			header := http.Header{"Authorization": {"Bearer " + ts.uiToken}}
			send := func(ctx context.Context) (int, error) {
				return boundCall(ctx, bounded, http.MethodGet, "/v1/pending?approver="+testApprover, header)
			}
			stalled := func() bool {
				return len(storetest.LockWaitersBehind(t, ts.Store.Pool, holderPID)) >= 1
			}
			return send, stalled
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
			capture := &logtest.Recorder{}
			logtest.SetDefault(t, capture)
			ts := newTestServerWith(t, func(*api.Deps) {})
			fake := clocktest.New(time.Now())
			bounded := ts.boundedURL(t, fake, testRequestBound)
			start := fake.Now()

			send, stalled := row.prepare(t, ts, bounded)
			reqCtx := testwait.Context(t)
			answered := make(chan boundAnswer, 1)
			go func() {
				status, err := send(reqCtx)
				answered <- boundAnswer{status: status, err: err}
			}()

			var early *boundAnswer
			testwait.Until(t, row.name+" to reach its stall or answer", func() (struct{}, bool) {
				select {
				case ans := <-answered:
					early = &ans
					return struct{}{}, true
				default:
				}
				return struct{}{}, stalled()
			})
			if early != nil {
				t.Fatalf("%s answered before its stall: status=%d err=%v", row.name, early.status, early.err)
			}

			wantDeadline := start.Add(testRequestBound)
			armed := fake.Armed()
			if len(armed) != 1 || !armed[0].Equal(wantDeadline) {
				t.Fatalf("%s armed %v on the request-bound clock at its stall, want one bound at %s",
					row.name, armed, wantDeadline.Format(time.RFC3339Nano))
			}
			select {
			case ans := <-answered:
				t.Fatalf("%s answered before its bound passed: status=%d err=%v", row.name, ans.status, ans.err)
			default:
			}

			fake.Advance(testRequestBound)
			ans := testwait.Receive(t, "the answer of "+row.name, answered)
			if ans.err != nil {
				t.Fatalf("%s: %v; want the broker's answer, since the caller still waits", row.name, ans.err)
			}
			if ans.status < 500 {
				t.Fatalf("the request that outlasted the bound was answered %d, want a 5xx", ans.status)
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

// boundRelease prepares the session's POST /v1/grants/{grantID}/values through bounded, its proof
// signed on the test goroutine for ts's own URL, which the broker reads as its public URL, and
// returns a goroutine-safe sender.
func boundRelease(t *testing.T, ts *testServer, bounded string, key *ecdsa.PrivateKey, enrollmentID, grantID string) func(context.Context) (int, error) {
	t.Helper()
	path := "/v1/grants/" + grantID + "/values"
	p, err := proof.Sign(key, enrollmentID, http.MethodPost, ts.URL+path, time.Now())
	if err != nil {
		t.Fatalf("proof.Sign: %v", err)
	}
	header := http.Header{"Proof": {p}}
	return func(ctx context.Context) (int, error) {
		return boundCall(ctx, bounded, http.MethodPost, path, header)
	}
}
