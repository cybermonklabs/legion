package api_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/kmssign/kmssigntest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	releaseCancelled     = `outcome="cancelled",code="HTTP_503",caller_class="session"`
	pendingListCancelled = `outcome="cancelled",code="HTTP_503",caller_class="account"`
)

func (ts *testServer) startCall(t *testing.T, method, path string, header http.Header, body io.Reader) heldRead {
	t.Helper()
	ctx, cut := context.WithCancel(testwait.Context(t))
	t.Cleanup(cut)
	request, err := http.NewRequestWithContext(ctx, method, ts.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	request.Header = header
	answered := make(chan heldAnswer, 1)
	go func() {
		resp, err := http.DefaultClient.Do(request)
		if err != nil {
			answered <- heldAnswer{err: err}
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		answered <- heldAnswer{status: resp.StatusCode, body: body, err: err}
	}()
	return heldRead{answered: answered, cut: cut}
}

func (ts *testServer) startRelease(t *testing.T, key *ecdsa.PrivateKey, enrollmentID, grantID string) heldRead {
	t.Helper()
	path := "/v1/grants/" + grantID + "/values"
	p, err := proof.Sign(key, enrollmentID, http.MethodPost, ts.URL+path, time.Now())
	if err != nil {
		t.Fatalf("proof.Sign: %v", err)
	}
	return ts.startCall(t, http.MethodPost, path, http.Header{"Proof": {p}}, nil)
}

func (ts *testServer) automaticGrant(t *testing.T, name string) (enrollmentID string, key *ecdsa.PrivateKey, grantID string) {
	t.Helper()
	enrollmentID, key = ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	_, body := ts.session(t, key, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": signAgentSecretRequest(t, key, ts.URL, "need it", name), "session_id": nil})
	created := decode[wireCreateRequestResponse](t, body)
	if created.GrantID == nil {
		t.Fatalf("POST /v1/requests for %s = %s, want an automatic grant", name, body)
	}
	return enrollmentID, key, *created.GrantID
}

type heldReads struct {
	secretstore.Reader
	entered chan<- struct{}
}

func (h heldReads) Read(ctx context.Context, source string, _ secretstore.ReadOptions) (string, error) {
	h.entered <- struct{}{}
	<-ctx.Done()
	return "", fmt.Errorf("secret manager %s/versions/latest: Canceled", source)
}

type failingReads struct{ secretstore.Reader }

func (failingReads) Read(context.Context, string, secretstore.ReadOptions) (string, error) {
	return "", errors.New("secret manager: Unavailable")
}

func errorLines(capture *logtest.Recorder, words ...string) []string {
	var lines []string
	for _, r := range capture.Records() {
		if r.Level < slog.LevelError {
			continue
		}
		for _, word := range words {
			if strings.Contains(r.Message, word) {
				lines = append(lines, r.Message)
				break
			}
		}
	}
	return lines
}

func (ts *testServer) endedCounted(t *testing.T, callerClass, cancelledLabels string) int {
	t.Helper()
	testwait.Until(t, "the ended call of "+callerClass+" to be counted", func() (struct{}, bool) {
		w := httptest.NewRecorder()
		ts.registry.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		for line := range strings.Lines(w.Body.String()) {
			if strings.HasPrefix(line, "broker_answers_total{") && strings.Contains(line, `caller_class="`+callerClass+`"`) &&
				(strings.Contains(line, `outcome="cancelled"`) || strings.Contains(line, `outcome="failed"`)) {
				return struct{}{}, true
			}
		}
		return struct{}{}, false
	})
	return ts.answersCounted(t, cancelledLabels)
}

const heldLoginValue = `{"type":"authorized_user","client_id":"client","client_secret":"secret","refresh_token":"refresh"}`

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // each row captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestAReleaseWhoseRequestEndedIsNoFailure(t *testing.T) {
	for _, row := range []struct {
		name, secret string
		stored       func(t *testing.T, ts *testServer)
		hold         func(ts *testServer, entered chan<- struct{})
	}{
		{"a read of the stored value", "WORKER_TOKEN", func(*testing.T, *testServer) {}, func(ts *testServer, entered chan<- struct{}) {
			ts.machine.Secrets = heldReads{Reader: ts.machine.Secrets, entered: entered}
		}},
		{"a mint", "HELD_LOGIN", func(t *testing.T, ts *testServer) {
			ts.Secrets.Put(policytest.TypeSecret("HELD_LOGIN", testApprover, policy.TierAgent, policy.TypeGoogleLogin, heldLoginValue))
			if status, body := ts.sessionReread(t, "HELD_LOGIN"); status != http.StatusOK {
				t.Fatalf("reread HELD_LOGIN = %d %s", status, body)
			}
		}, func(ts *testServer, entered chan<- struct{}) {
			ts.machine.Minters = map[string]requests.TypeMinter{
				policy.TypeGoogleLogin: {Mint: func(ctx context.Context, _ secrets.MintRequest) (secrets.Minted, error) {
					entered <- struct{}{}
					<-ctx.Done()
					return secrets.Minted{}, fmt.Errorf("%w: Google was cancelled before it answered", secrets.ErrMintUpstream)
				}},
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
			capture := &logtest.Recorder{}
			logtest.SetDefault(t, capture)
			ts := newTestServerWith(t, func(*api.Deps) {})
			row.stored(t, ts)
			enrollmentID, key, grantID := ts.automaticGrant(t, row.secret)
			entered := make(chan struct{}, 1)
			row.hold(ts, entered)
			release := ts.startRelease(t, key, enrollmentID, grantID)
			testwait.Receive(t, "the release of "+row.secret+" to reach its held step", entered)
			release.gaveUp(t, "POST /v1/grants/{id}/values of "+row.secret)
			if n := ts.endedCounted(t, "session", releaseCancelled); n != 1 {
				t.Fatalf("broker_answers_total{%s} = %d, want 1: the release its caller ended", releaseCancelled, n)
			}
			if lines := errorLines(capture, "read grant values", requests.MintFailedMessage); len(lines) != 0 {
				t.Fatalf("the release its caller ended logged %q, want no failure line", lines)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestAReleaseWhoseStoreFailsWhileItsRequestLivesIsAFailure(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	ts := newTestServerWith(t, func(*api.Deps) {})
	enrollmentID, key, grantID := ts.automaticGrant(t, "WORKER_TOKEN")
	ts.machine.Secrets = failingReads{Reader: ts.machine.Secrets}
	status, body := ts.session(t, key, enrollmentID, http.MethodPost, "/v1/grants/"+grantID+"/values", nil)
	if status != http.StatusInternalServerError || decode[wireError](t, body).Code != "INTERNAL" {
		t.Fatalf("POST values whose store read failed = %d %s, want 500 INTERNAL", status, body)
	}
	if lines := errorLines(capture, "read grant values"); len(lines) != 1 {
		t.Fatalf("the failed store read logged %q, want one \"broker: read grant values failed\" line", lines)
	}
}

// testSession is a google-session secret every session may ask for, served, with check as the
// minter Create asks before it writes the request.
const testSession = "SESSION_ASSERTION"

func newGoogleSessionServer(t *testing.T, check requests.Minter) *testServer {
	t.Helper()
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.Machine.Minters = map[string]requests.TypeMinter{policy.TypeGoogleSession: {Mint: check}}
	})
	ts.Secrets.Put(policytest.TypeSecret(testSession, policy.OwnerShared, policy.TierAgent, policy.TypeGoogleSession, policytest.TypeValue(policy.TypeGoogleSession)))
	if status, body := ts.sessionReread(t, testSession); status != http.StatusOK {
		t.Fatalf("reread %s = %d %s", testSession, status, body)
	}
	return ts
}

func (ts *testServer) requestRows(t *testing.T) int {
	t.Helper()
	var rows int
	if err := ts.Store.Pool.QueryRow(t.Context(), `select count(*) from requests`).Scan(&rows); err != nil {
		t.Fatalf("count the requests written: %v", err)
	}
	return rows
}

// TestCreateAnswersAGoogleSessionItCannotSignForAsOneMintFailure: a google-session secret this
// deployment cannot sign for is refused before a request exists, as 502 MINT_FAILED naming the
// secret, with the check's one line for the operator and no signature. Neither the answer nor the
// line holds the stored value or the key version. Controls: drop the route's case, and the answer
// is 500 INTERNAL with a second line; quote the version in the binding refusal, and it is answered.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // each row captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestCreateAnswersAGoogleSessionItCannotSignForAsOneMintFailure(t *testing.T) {
	const canary = "stored-value-canary-51c8"
	version := policytest.FixtureGoogleSessionKeyVersion
	for _, row := range []struct {
		name, class string
		bound       map[string]string
		stored      string
	}{
		{"no binding", "binding", nil, ""},
		{"a binding to another key version", "binding", map[string]string{testSession: version + "7"}, ""},
		{"a value changed since the policy read it", "stored-value", map[string]string{testSession: version},
			strings.Replace(policytest.TypeValue(policy.TypeGoogleSession), "dev-box-acme-dev", canary, 1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
			capture := &logtest.Recorder{}
			logtest.SetDefault(t, capture)
			kms := kmssigntest.Start(t)
			ts := newGoogleSessionServer(t, secrets.GoogleSession{Signers: kms.Client(), KeyVersions: row.bound}.Mint)
			if row.stored != "" {
				ts.Secrets.Put(policytest.TypeSecret(testSession, policy.OwnerShared, policy.TierAgent, policy.TypeGoogleSession, row.stored))
			}
			enrollmentID, key := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
			status, body := ts.session(t, key, enrollmentID, http.MethodPost, "/v1/requests",
				map[string]any{"request": signAgentSecretRequestFor(t, key, ts.URL, "reach the bucket", 300, testSession), "session_id": nil})
			if refused := decode[wireError](t, body); status != http.StatusBadGateway || refused.Code != "MINT_FAILED" || !strings.Contains(refused.Error, testSession) {
				t.Errorf("POST /v1/requests = %d %s, want 502 MINT_FAILED naming the secret", status, body)
			}
			if lines := errorLines(capture, requests.MintFailedMessage, "create request"); !slices.Equal(lines, []string{requests.MintFailedMessage}) {
				t.Errorf("the refusal logged %q, want the one %q line", lines, requests.MintFailedMessage)
			}
			said := string(body)
			for _, r := range capture.Records() {
				r.Attrs(func(a slog.Attr) bool {
					if r.Message == requests.MintFailedMessage && a.Key == "class" && a.Value.String() != row.class {
						t.Errorf("the line's class is %s, want %s", a.Value, row.class)
					}
					if r.Message == requests.MintFailedMessage {
						said += "\n" + a.Value.String()
					}
					return true
				})
			}
			if strings.Contains(said, canary) || strings.Contains(said, "cryptoKeyVersions") {
				t.Errorf("the answer or its line holds the stored value or a key version: %s", said)
			}
			if asked, rows := kms.Asked(), ts.requestRows(t); len(asked) != 0 || rows != 0 {
				t.Errorf("the refused request asked Cloud KMS %d times and wrote %d requests, want neither", len(asked), rows)
			}
		})
	}
}

// TestACreateWhoseRequestEndedIsNoFailure: a Create whose caller goes away while the broker checks
// a google-session secret is counted cancelled and writes no failure line, whether the caller left
// before a minter was asked or while one was answering. Control: drop the route's case, and the
// first row writes "broker: create request failed" and the second is counted failed.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // each row captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestACreateWhoseRequestEndedIsNoFailure(t *testing.T) {
	for _, row := range []struct {
		name string
		hold func(ts *testServer, entered chan<- struct{})
	}{
		{"the read of the stored value", func(ts *testServer, entered chan<- struct{}) {
			ts.machine.Secrets = heldReads{Reader: ts.machine.Secrets, entered: entered}
		}},
		{"the minter's own refusal", func(ts *testServer, entered chan<- struct{}) {
			ts.machine.Minters = map[string]requests.TypeMinter{policy.TypeGoogleSession: {Mint: func(ctx context.Context, _ secrets.MintRequest) (secrets.Minted, error) {
				entered <- struct{}{}
				<-ctx.Done()
				return secrets.Minted{}, secrets.ErrMintNotBound
			}}}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
			capture := &logtest.Recorder{}
			logtest.SetDefault(t, capture)
			ts := newGoogleSessionServer(t, secrets.GoogleSession{}.Mint)
			enrollmentID, key := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
			entered := make(chan struct{}, 1)
			row.hold(ts, entered)
			p, err := proof.Sign(key, enrollmentID, http.MethodPost, ts.URL+"/v1/requests", time.Now())
			if err != nil {
				t.Fatalf("proof.Sign: %v", err)
			}
			body, err := json.Marshal(map[string]any{"request": signAgentSecretRequestFor(t, key, ts.URL, "reach the bucket", 300, testSession), "session_id": nil})
			if err != nil {
				t.Fatal(err)
			}
			create := ts.startCall(t, http.MethodPost, "/v1/requests", http.Header{"Proof": {p}, "Content-Type": {"application/json"}}, bytes.NewReader(body))
			testwait.Receive(t, "the request to reach "+row.name, entered)
			create.gaveUp(t, "POST /v1/requests for "+testSession)
			if n := ts.endedCounted(t, "session", releaseCancelled); n != 1 {
				t.Errorf("broker_answers_total{%s} = %d, want 1: the request its caller ended", releaseCancelled, n)
			}
			if lines := errorLines(capture, "create request", requests.MintFailedMessage); len(lines) != 0 {
				t.Errorf("the request its caller ended logged %q, want no failure line", lines)
			}
			if rows := ts.requestRows(t); rows != 0 {
				t.Errorf("the request its caller ended wrote %d requests, want none", rows)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestACreateWhoseStoreFailsWhileItsRequestLivesIsAFailure(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	ts := newGoogleSessionServer(t, secrets.GoogleSession{}.Mint)
	enrollmentID, key := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	ts.machine.Secrets = failingReads{Reader: ts.machine.Secrets}
	status, body := ts.session(t, key, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": signAgentSecretRequestFor(t, key, ts.URL, "reach the bucket", 300, testSession), "session_id": nil})
	if status != http.StatusInternalServerError || decode[wireError](t, body).Code != "INTERNAL" {
		t.Fatalf("POST /v1/requests whose store read failed = %d %s, want 500 INTERNAL", status, body)
	}
	if lines := errorLines(capture, "create request", requests.MintFailedMessage); !slices.Equal(lines, []string{"broker: create request failed"}) {
		t.Fatalf("the failed store read logged %q, want one \"broker: create request failed\" line", lines)
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestAPendingListWhoseRequestEndedIsNoFailure(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	ts := newTestServerWith(t, func(*api.Deps) {})
	path := "/v1/pending?approver=" + testApprover

	holder, release := ts.lockHeld(t, "credential_requests")
	read := ts.startCall(t, http.MethodGet, path, http.Header{"Authorization": {"Bearer " + ts.uiToken}}, nil)
	storetest.AwaitLockWaiters(t, ts.Store.Pool, holder, 1)
	read.gaveUp(t, "GET /v1/pending")
	if n := ts.endedCounted(t, "account", pendingListCancelled); n != 1 {
		t.Fatalf("broker_answers_total{%s} = %d, want 1: the list read its caller ended", pendingListCancelled, n)
	}
	if lines := errorLines(capture, "list pending requests"); len(lines) != 0 {
		t.Fatalf("the list read its caller ended logged %q, want no failure line", lines)
	}
	release()

	if _, err := ts.Store.Pool.Exec(t.Context(), "alter table credential_requests rename to credential_requests_gone"); err != nil {
		t.Fatalf("take the credential_requests table away: %v", err)
	}
	if status, body := ts.ui(t, http.MethodGet, path, nil); status != http.StatusInternalServerError || decode[wireError](t, body).Code != "INTERNAL" {
		t.Fatalf("GET /v1/pending whose read the store failed = %d %s, want 500 INTERNAL", status, body)
	}
	if lines := errorLines(capture, "list pending requests"); len(lines) != 1 {
		t.Fatalf("the failed list read logged %q, want one \"broker: list pending requests failed\" line", lines)
	}
}
