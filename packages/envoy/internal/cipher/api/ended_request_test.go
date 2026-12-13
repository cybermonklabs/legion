package api_test

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The series of an answer whose request ended before the broker answered it: a session's release
// and an account's read of the pending list, each counted cancelled under the 503 REQUEST_ENDED it
// was answered with, which its caller never reads.
const (
	releaseCancelled     = `outcome="cancelled",code="HTTP_503",caller_class="session"`
	pendingListCancelled = `outcome="cancelled",code="HTTP_503",caller_class="account"`
)

// startCall sends method path with header on a goroutine of its own, so the test can end it as a
// caller that gives up does (heldRead.gaveUp) while the broker still works on it.
func (ts *testServer) startCall(t *testing.T, method, path string, header http.Header) heldRead {
	t.Helper()
	ctx, cut := context.WithCancel(testwait.Context(t))
	t.Cleanup(cut)
	request, err := http.NewRequestWithContext(ctx, method, ts.URL+path, nil)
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

// startRelease sends the session's POST /v1/grants/{grantID}/values on a goroutine of its own.
func (ts *testServer) startRelease(t *testing.T, key *ecdsa.PrivateKey, enrollmentID, grantID string) heldRead {
	t.Helper()
	path := "/v1/grants/" + grantID + "/values"
	p, err := proof.Sign(key, enrollmentID, http.MethodPost, ts.URL+path, time.Now())
	if err != nil {
		t.Fatalf("proof.Sign: %v", err)
	}
	return ts.startCall(t, http.MethodPost, path, http.Header{"Proof": {p}})
}

// automaticGrant is a new session's automatic grant of name.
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

// heldReads is a store whose every read says so on entered and waits until its context ends,
// then fails as Secret Manager answers a call whose caller cancelled it: a gRPC Canceled, which
// wraps no context error.
type heldReads struct {
	secretstore.Reader
	entered chan<- struct{}
}

func (h heldReads) Read(ctx context.Context, source string, _ secretstore.ReadOptions) (string, error) {
	h.entered <- struct{}{}
	<-ctx.Done()
	return "", fmt.Errorf("secret manager %s/versions/latest: Canceled", source)
}

// failingReads is a store whose every read fails while its caller still waits.
type failingReads struct{ secretstore.Reader }

func (failingReads) Read(context.Context, string, secretstore.ReadOptions) (string, error) {
	return "", errors.New("secret manager: Unavailable")
}

// errorLines are the messages of capture's records at ERROR or above that hold any of words.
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

// endedCounted waits until ts has counted the answer of a call its caller ended, of callerClass,
// as cancelled or as a failure, so a broker that counts it failed fails the row at once rather
// than at the test's bound, and answers how many it counted cancelled under cancelledLabels.
func (ts *testServer) endedCounted(t *testing.T, callerClass, cancelledLabels string) int {
	t.Helper()
	testwait.Until(t, "the ended call of "+callerClass+" to be counted", func() (struct{}, bool) {
		return struct{}{}, ts.endedAnswerCounted(t, callerClass)
	})
	return ts.answersCounted(t, cancelledLabels)
}

func (ts *testServer) endedAnswerCounted(t *testing.T, callerClass string) bool {
	t.Helper()
	w := httptest.NewRecorder()
	ts.registry.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for line := range strings.Lines(w.Body.String()) {
		if strings.HasPrefix(line, "broker_answers_total{") && strings.Contains(line, `caller_class="`+callerClass+`"`) &&
			(strings.Contains(line, `outcome="cancelled"`) || strings.Contains(line, `outcome="failed"`)) {
			// Counter.Inc publishes a new series at zero before adding its first answer.
			_, value, _ := strings.Cut(line, "} ")
			n, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil {
				t.Fatalf("invalid answer count %q: %v", value, err)
			}
			if n > 0 {
				return true
			}
		}
	}
	return false
}

func TestAnEndedAnswerNeedsAPositiveCount(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, outcome, code, callerClass string
		want                             bool
	}{
		{"cancelled release", "cancelled", "HTTP_503", "session", true},
		{"failed store read", "failed", "HTTP_500", "session", true},
		{"another caller", "cancelled", "HTTP_503", "account", false},
		{"served release", "served", "HTTP_200", "session", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			ts := &testServer{registry: metrics.New()}
			answers := answer.NewAnswers(ts.registry)
			answers.Declare([2]string{"outcome", "cancelled"}, [2]string{"code", "HTTP_503"}, [2]string{"caller_class", "session"})
			labels := [][2]string{{"outcome", row.outcome}, {"code", row.code}, {"caller_class", row.callerClass}}
			answers.Declare(labels...)
			if ts.endedAnswerCounted(t, "session") {
				t.Fatal("a zero-valued series was read as a counted answer")
			}
			answers.Inc(labels...)
			if got := ts.endedAnswerCounted(t, "session"); got != row.want {
				t.Fatalf("a positive %s answer of %s counted as ended = %t, want %t", row.outcome, row.callerClass, got, row.want)
			}
		})
	}
}

// heldLoginValue is a google-login secret's stored value, which no row here mints from.
const heldLoginValue = `{"type":"authorized_user","client_id":"client","client_secret":"secret","refresh_token":"refresh"}`

// TestAReleaseWhoseRequestEndedIsNoFailure: a release whose caller goes away while the broker reads
// the stored value, or while its minter waits on Google, failed on the request's end and not on
// the store, the upstream or the broker: it is counted cancelled under the 503 REQUEST_ENDED, and
// writes neither "broker: read grant values failed" nor "broker: mint failed", as a reread and a
// held read whose caller went away write nothing.
//
// The named revert: answer a release's error as before, whatever the request's context, and the
// value read writes "broker: read grant values failed" and the mint "broker: mint failed".
func TestAReleaseWhoseRequestEndedIsNoFailure(t *testing.T) {
	// Not parallel: each row captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
	for _, row := range []struct {
		name, secret string
		// stored puts the row's secret in ts's store, where the fixture does not hold it.
		stored func(t *testing.T, ts *testServer)
		// hold makes ts's release of the secret say so on entered and wait until its request ends.
		hold func(ts *testServer, entered chan<- struct{})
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
			ts.machine.Minters = map[string]requests.Minter{
				policy.TypeGoogleLogin: func(ctx context.Context, _ secrets.MintRequest) (secrets.Minted, error) {
					entered <- struct{}{}
					<-ctx.Done()
					return secrets.Minted{}, fmt.Errorf("%w: Google was cancelled before it answered", secrets.ErrMintUpstream)
				},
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

// TestAReleaseWhoseStoreFailsWhileItsRequestLivesIsAFailure: a release whose read of the stored
// value fails while its caller still waits is the store's failure: 500 INTERNAL with its
// "broker: read grant values failed" line at ERROR. TestAFailedMintIs502MintFailed holds the same
// of a mint that fails while its release lives.
func TestAReleaseWhoseStoreFailsWhileItsRequestLivesIsAFailure(t *testing.T) {
	// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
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

// TestAPendingListWhoseRequestEndedIsNoFailure: a read of the pending list whose caller goes away
// while the store holds the read is counted cancelled under the 503 REQUEST_ENDED and writes no
// "broker: list pending requests failed", while a read the store fails for a caller still waiting
// is that 500 INTERNAL and that line.
//
// The named revert: answer every failed read as before, and the ended read writes the line.
func TestAPendingListWhoseRequestEndedIsNoFailure(t *testing.T) {
	// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	ts := newTestServerWith(t, func(*api.Deps) {})
	path := "/v1/pending?approver=" + testApprover

	holder, release := ts.lockHeld(t, "credential_requests")
	read := ts.startCall(t, http.MethodGet, path, http.Header{"Authorization": {"Bearer " + ts.uiToken}})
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
