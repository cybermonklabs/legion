package api_test

// request_session_test.go drives which session a request belongs to over the routes a session
// calls. Every session that signs as one person's sign-in signs with that sign-in's one key, so the
// broker holds one enrollment for all of them, and the session id each sends in a request's body is
// what tells them apart in the diagnostics. A pending refusal and a status read name the
// requesting session and its reason.

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
)

// signInSession is one agent session that signs as a person's sign-in: the sign-in's enrollment
// and key, which every such session shares, and the session id this one sends ("" for none, as an
// agent-secrets of a release before the session's cancel sends on its cancel).
type signInSession struct {
	enrolled
	session string
}

// wireSessionRefusal is the body of a 409 REQUEST_PENDING refusal.
type wireSessionRefusal struct {
	Code         string  `json:"code"`
	Error        string  `json:"error"`
	RequestID    string  `json:"request_id"`
	SessionID    *string `json:"session_id"`
	SessionTitle string  `json:"session_title"`
	Reason       string  `json:"reason"`
	ThisSession  bool    `json:"this_session"`
}

// askFor asks for names as s, for lifetime seconds, with reason, and answers the broker's status
// and body.
func (ts *testServer) askFor(t *testing.T, s signInSession, lifetime int, reason string, names ...string) (int, []byte) {
	t.Helper()
	body := map[string]any{"request": signAgentSecretRequestFor(t, s.key, ts.URL, reason, lifetime, names...), "session_id": nil}
	if s.session != "" {
		body["session_id"] = s.session
	}
	return ts.session(t, s.key, s.id, http.MethodPost, "/v1/requests", body)
}

// ownerProxyReason is the reason session A's request signs.
const ownerProxyReason = "renew the token the overnight code-owner approvals use"

// twoSessionsOfOneSignIn is a broker whose Envoy knows session-a by its title, a person's sign-in
// on one box, and sessions A and B signing as it, A having asked for DEEL_API_KEY for ten
// minutes: the request waits for its person.
func twoSessionsOfOneSignIn(t *testing.T) (ts *testServer, a, b signInSession, requestID string) {
	t.Helper()
	ts = newTestServerWith(t, func(d *api.Deps) {
		d.SessionTitle = func(_ context.Context, session string) string {
			if session == "session-a" {
				return "the owner proxy"
			}
			return ""
		}
	})
	box, key := ts.mintLauncherCredential(t, testApprover, "example-host-one")
	signIn := ts.enrolSession(t, launcherLogin{id: box, key: key}, "")
	a, b = signInSession{signIn, "session-a"}, signInSession{signIn, "session-b"}
	status, body := ts.askFor(t, a, 600, ownerProxyReason, "DEEL_API_KEY")
	created := decode[wireCreateRequestResponse](t, body)
	if status != http.StatusOK || created.State != "pending" || created.RecordID == nil {
		t.Fatalf("session A's request = %d %s, want it pending on a record", status, body)
	}
	return ts, a, b, created.RequestID
}

// TestRequestPendingNamesWhoseRequestIsWaiting: session B asking for the name of session A's
// waiting request for another lifetime is refused 409 REQUEST_PENDING naming A's request, session
// A, its title and its reason, and calling it no request of this session's; A asking again for
// another lifetime is refused naming the request as this session's.
func TestRequestPendingNamesWhoseRequestIsWaiting(t *testing.T) {
	t.Parallel()
	ts, a, b, requestID := twoSessionsOfOneSignIn(t)

	status, body := ts.askFor(t, b, 900, "read the deel invoices", "DEEL_API_KEY")
	refusal := decode[wireSessionRefusal](t, body)
	if status != http.StatusConflict || refusal.Code != "REQUEST_PENDING" || refusal.RequestID != requestID ||
		refusal.SessionID == nil || *refusal.SessionID != "session-a" || refusal.SessionTitle != "the owner proxy" ||
		refusal.Reason != ownerProxyReason || refusal.ThisSession {
		t.Fatalf("session B's request beside session A's = %d %s, want 409 REQUEST_PENDING naming %s of session-a, its title and its reason, not this session's", status, body, requestID)
	}
	for _, want := range []string{requestID, "session-a", "the owner proxy", ownerProxyReason, "not this session's"} {
		if !strings.Contains(refusal.Error, want) {
			t.Fatalf("session B's REQUEST_PENDING says %q, want it to say %q", refusal.Error, want)
		}
	}

	status, body = ts.askFor(t, a, 900, ownerProxyReason, "DEEL_API_KEY")
	refusal = decode[wireSessionRefusal](t, body)
	if status != http.StatusConflict || refusal.Code != "REQUEST_PENDING" || refusal.RequestID != requestID || !refusal.ThisSession ||
		refusal.SessionID == nil || *refusal.SessionID != "session-a" || !strings.Contains(refusal.Error, "this session's request") {
		t.Fatalf("session A asking again for another lifetime = %d %s, want 409 REQUEST_PENDING calling %s this session's request", status, body, requestID)
	}

	a.session = ""
	status, body = ts.askFor(t, a, 900, ownerProxyReason, "DEEL_API_KEY")
	refusal = decode[wireSessionRefusal](t, body)
	if status != http.StatusConflict || refusal.Code != "REQUEST_PENDING" || refusal.RequestID != requestID ||
		refusal.SessionID == nil || *refusal.SessionID != "session-a" || refusal.SessionTitle != "the owner proxy" ||
		refusal.Reason != ownerProxyReason || refusal.ThisSession || strings.Contains(refusal.Error, "this session's") {
		t.Fatalf("ask with no caller session id = %d %s, want 409 REQUEST_PENDING naming session-a without claiming a match or mismatch", status, body)
	}
}

// wireRequestRead is what GET /v1/requests/{id} answers of who made a request and for what.
type wireRequestRead struct {
	State     string  `json:"state"`
	SessionID *string `json:"session_id"`
	Reason    string  `json:"reason"`
	Secrets   []struct {
		Name     string `json:"name"`
		Decision string `json:"decision"`
	} `json:"secrets"`
	CreatedAt time.Time `json:"created_at"`
}

// TestARequestsReadNamesTheSessionThatMadeIt: every session of the sign-in reads, on GET
// /v1/requests/{id}, the session that made the request, its reason, its names and when it was made.
// An enrollment's registered session id takes precedence over an id in the request body.
func TestARequestsReadNamesTheSessionThatMadeIt(t *testing.T) {
	t.Parallel()
	ts, _, b, requestID := twoSessionsOfOneSignIn(t)
	before := time.Now().Add(-time.Minute)

	status, body := ts.readAs(t, b.enrolled, requestID)
	read := decode[wireRequestRead](t, body)
	if status != http.StatusOK || read.State != "pending" || read.SessionID == nil || *read.SessionID != "session-a" ||
		read.Reason != ownerProxyReason || len(read.Secrets) != 1 || read.Secrets[0].Name != "DEEL_API_KEY" ||
		read.Secrets[0].Decision != "approval" || read.CreatedAt.Before(before) {
		t.Fatalf("session B reading session A's request %s = %d %s, want it pending, of session-a, with its reason, DEEL_API_KEY and when it was made", requestID, status, body)
	}

	box, key := ts.mintLauncherCredential(t, testApprover, "example-host-two")
	registered := signInSession{ts.enrolSession(t, launcherLogin{id: box, key: key}, "registered-session"), "body-session"}
	status, body = ts.askFor(t, registered, 600, "a request with a different body session", "SHARED_KEY")
	created := decode[wireCreateRequestResponse](t, body)
	if status != http.StatusOK {
		t.Fatalf("the registered session's request = %d %s, want 200", status, body)
	}
	status, body = ts.readAs(t, registered.enrolled, created.RequestID)
	if got := decode[struct {
		SessionID *string `json:"session_id"`
	}](t, body).SessionID; status != http.StatusOK || got == nil || *got != "registered-session" {
		t.Fatalf("reading request %s = %d %s, want the enrollment's session registered-session", created.RequestID, status, body)
	}
	registered.session = "another-body-session"
	status, body = ts.askFor(t, registered, 900, "a different lifetime", "SHARED_KEY")
	refusal := decode[wireSessionRefusal](t, body)
	if status != http.StatusConflict || refusal.Code != "REQUEST_PENDING" || refusal.RequestID != created.RequestID ||
		refusal.SessionID == nil || *refusal.SessionID != "registered-session" || !refusal.ThisSession {
		t.Fatalf("request under registered session = %d %s, want 409 REQUEST_PENDING naming registered-session as this session", status, body)
	}
}
