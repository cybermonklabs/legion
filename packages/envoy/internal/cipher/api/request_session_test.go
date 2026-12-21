package api_test

// request_session_test.go drives which session a request belongs to over the routes a session
// calls. Every session that signs as one person's sign-in signs with that sign-in's one key, so the
// broker holds one enrollment for all of them, and the session id each sends in a request's body is
// what tells them apart. Only the session that made a request cancels it; the one-pending-request
// rule, which spans the enrollment, names whose request is waiting and calls it this session's only
// when it is; and the request's read names the session that made it, its reason, its names and when
// it was made.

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

// wireSessionRefusal is the body of a refusal that says whose request it is: 409 REQUEST_PENDING
// and 403 NOT_THIS_SESSION.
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

// cancelFor is POST /v1/requests/{id}/cancel as s, naming its session in the body, and with no body
// at all for a session that names none.
func (ts *testServer) cancelFor(t *testing.T, s signInSession, request string) (int, []byte) {
	t.Helper()
	var body any
	if s.session != "" {
		body = map[string]any{"session_id": s.session}
	}
	return ts.session(t, s.key, s.id, http.MethodPost, "/v1/requests/"+request+"/cancel", body)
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

// TestASessionCannotCancelAnotherSessionsRequestOfOneSignIn: session B of a person's sign-in is
// refused 403 NOT_THIS_SESSION, naming session A, when it cancels A's request, whether it names its
// own session or none, and A's request stays pending; A's own cancel ends it. Once it is decided,
// B's cancel is answered 409 REQUEST_TERMINAL, as A's is: a decided request waits on nobody.
func TestASessionCannotCancelAnotherSessionsRequestOfOneSignIn(t *testing.T) {
	t.Parallel()
	ts, a, b, requestID := twoSessionsOfOneSignIn(t)

	for _, caller := range []signInSession{b, {b.enrolled, ""}} {
		status, body := ts.cancelFor(t, caller, requestID)
		refusal := decode[wireSessionRefusal](t, body)
		if status != http.StatusForbidden || refusal.Code != "NOT_THIS_SESSION" || refusal.RequestID != requestID ||
			refusal.SessionID == nil || *refusal.SessionID != "session-a" || refusal.SessionTitle != "the owner proxy" ||
			!strings.Contains(refusal.Error, "session-a") || !strings.Contains(refusal.Error, "the owner proxy") {
			t.Fatalf("session %q cancelling session A's request %s = %d %s, want 403 NOT_THIS_SESSION naming session-a and its title", caller.session, requestID, status, body)
		}
		ts.wantState(t, a.enrolled, requestID, "pending")
	}

	if status, body := ts.cancelFor(t, a, requestID); status != http.StatusOK || decode[stateBody](t, body).State != "cancelled" {
		t.Fatalf("session A cancelling its own request %s = %d %s, want 200 cancelled", requestID, status, body)
	}
	ts.wantState(t, b.enrolled, requestID, "cancelled")
	if status, body := ts.cancelFor(t, b, requestID); status != http.StatusConflict || decode[wireError](t, body).Code != "REQUEST_TERMINAL" {
		t.Fatalf("session B cancelling session A's cancelled request %s = %d %s, want 409 REQUEST_TERMINAL", requestID, status, body)
	}
}

func TestCancelRejectsInvalidBodiesWithoutEndingTheRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body any
		code string
	}{
		{"whitespace in session id", map[string]string{"session_id": "session a"}, "SESSION_ID_INPUT"},
		{"control character in session id", map[string]string{"session_id": "session\x00a"}, "SESSION_ID_INPUT"},
		{"129 runes in session id", map[string]string{"session_id": strings.Repeat("é", 129)}, "SESSION_ID_INPUT"},
		{"body is not an object", []string{"session-a"}, "INVALID_CANCEL"},
		{"unknown field", map[string]any{"session_id": "session-a", "unknown": true}, "INVALID_CANCEL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ts, a, _, requestID := twoSessionsOfOneSignIn(t)
			status, body := ts.session(t, a.key, a.id, http.MethodPost, "/v1/requests/"+requestID+"/cancel", tc.body)
			if status != http.StatusBadRequest || decode[wireError](t, body).Code != tc.code {
				t.Errorf("cancel = %d %s, want 400 %s", status, body, tc.code)
			}
			ts.wantState(t, a.enrolled, requestID, "pending")
		})
	}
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
// A request whose body named no session reads the session its enrollment records.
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
	registered := signInSession{ts.enrolSession(t, launcherLogin{id: box, key: key}, "registered-session"), ""}
	status, body = ts.askFor(t, registered, 600, "a request whose body names no session", "SHARED_KEY")
	created := decode[wireCreateRequestResponse](t, body)
	if status != http.StatusOK {
		t.Fatalf("the registered session's request = %d %s, want 200", status, body)
	}
	status, body = ts.readAs(t, registered.enrolled, created.RequestID)
	if got := decode[struct {
		SessionID *string `json:"session_id"`
	}](t, body).SessionID; status != http.StatusOK || got == nil || *got != "registered-session" {
		t.Fatalf("reading request %s, whose body named no session = %d %s, want the enrollment's session registered-session", created.RequestID, status, body)
	}
}
