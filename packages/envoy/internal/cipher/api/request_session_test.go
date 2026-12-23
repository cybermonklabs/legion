package api_test

// request_session_test.go drives which session a request belongs to over the routes a session
// calls. Every session that signs as one person's sign-in signs with that sign-in's one key, so the
// broker holds one enrollment for all of them, and the session id each sends in a request's body is
// what tells them apart in the diagnostics. A pending refusal and a status read name the
// requesting session and its reason.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

// signInSession is one agent session that signs with a person's shared sign-in key.
type signInSession struct {
	enrolled
	session string
}

// wireSessionRefusal is the body of a 409 REQUEST_PENDING refusal.
type wireSessionRefusal struct {
	Code        string  `json:"code"`
	Error       string  `json:"error"`
	RequestID   string  `json:"request_id"`
	SessionID   *string `json:"session_id"`
	Reason      string  `json:"reason"`
	ThisSession bool    `json:"this_session"`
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

// twoSessionsOfOneSignIn creates two sessions under a shared sign-in, with the first session's
// request waiting for approval.
func twoSessionsOfOneSignIn(t *testing.T) (ts *testServer, a, b signInSession, requestID string) {
	t.Helper()
	ts = newTestServer(t)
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

// Another session gets its own pending request. A different lifetime in the same session
// receives the original request's diagnostic instead.
func TestRequestPendingNamesWhoseRequestIsWaiting(t *testing.T) {
	t.Parallel()
	ts, a, b, requestID := twoSessionsOfOneSignIn(t)

	status, body := ts.askFor(t, b, 900, "read the deel invoices", "DEEL_API_KEY")
	if status != http.StatusOK {
		t.Fatalf("session B's request beside session A's = %d %s, want its own pending request", status, body)
	}
	created := decode[wireCreateRequestResponse](t, body)
	if created.State != "pending" || created.RequestID == requestID || created.RecordID == nil {
		t.Fatalf("session B's response = %+v, want its own pending request and approval card", created)
	}

	status, body = ts.askFor(t, a, 900, ownerProxyReason, "DEEL_API_KEY")
	refusal := decode[wireSessionRefusal](t, body)
	if status != http.StatusConflict || refusal.Code != "REQUEST_PENDING" || refusal.RequestID != requestID || !refusal.ThisSession ||
		refusal.SessionID == nil || *refusal.SessionID != "session-a" || refusal.Reason != ownerProxyReason ||
		!strings.Contains(refusal.Error, "this session's request") || !strings.Contains(refusal.Error, ownerProxyReason) {
		t.Fatalf("session A asking again for another lifetime = %d %s, want 409 REQUEST_PENDING calling %s this session's request", status, body, requestID)
	}

	a.session = ""
	status, body = ts.askFor(t, a, 900, ownerProxyReason, "DEEL_API_KEY")
	unnamed := decode[wireCreateRequestResponse](t, body)
	if status != http.StatusOK || unnamed.State != "pending" || unnamed.RequestID == requestID || unnamed.RequestID == created.RequestID || unnamed.RecordID == nil {
		t.Fatalf("request with no caller session id beside named requests = %d %s, want its own pending request", status, body)
	}
}

func TestPendingRefusalReportsOnlyTheMatchedRequestsUsableTitle(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	box, key := ts.mintLauncherCredential(t, testApprover, "example-host-one")
	enrollment := ts.enrolSession(t, launcherLogin{id: box, key: key}, "")
	for _, c := range []struct{ session, labelID, title, want string }{
		{"session-a", "session-a", "Review the changes", "Review the changes"},
		{"session-b", "unrelated-session", "Not this session's title", ""},
		{"session-c", "session-c", "unsafe\u202etitle", ""},
	} {
		lifetime := 600
		signed, err := record.SignAgentRequest(enrollment.key, ts.URL, []string{"DEEL_API_KEY"}, ownerProxyReason, &lifetime, nil, time.Now(), &record.SessionLabel{ID: c.labelID, Title: c.title})
		if err != nil {
			t.Fatal(err)
		}
		status, body := ts.session(t, enrollment.key, enrollment.id, http.MethodPost, "/v1/requests", map[string]any{"request": signed, "session_id": c.session})
		created := decode[wireCreateRequestResponse](t, body)
		if status != http.StatusOK || created.State != "pending" || created.RequestID == "" {
			t.Fatalf("request for %s = %d %s, want its own pending request", c.session, status, body)
		}
		status, body = ts.askFor(t, signInSession{enrollment, c.session}, 900, "retry", "DEEL_API_KEY")
		refusal := decode[struct {
			wireSessionRefusal
			Title string `json:"session_title"`
		}](t, body)
		if status != http.StatusConflict || refusal.RequestID != created.RequestID || refusal.Reason != ownerProxyReason || refusal.Title != c.want {
			t.Errorf("refusal for %s = %d %s, want the pending request's reason and title %q", c.session, status, body, c.want)
		}
		if c.want == "" && strings.Contains(refusal.Error, c.title) {
			t.Errorf("refusal exposed a title that does not belong to %s or is not printable: %q", c.session, refusal.Error)
		}
	}
}

func TestPendingOverlapOfAnUnnamedSessionIsItsOwn(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	id, key := ts.newSessionEnrollment(t, t.Name(), testApprover)
	caller := signInSession{enrolled: enrolled{id: id, key: key}}
	status, body := ts.askFor(t, caller, 600, ownerProxyReason, "DEEL_API_KEY")
	created := decode[wireCreateRequestResponse](t, body)
	if status != http.StatusOK || created.State != "pending" || created.RecordID == nil {
		t.Fatalf("first unnamed request = %d %s, want its own pending request", status, body)
	}
	status, body = ts.askFor(t, caller, 900, "read the invoices later", "DEEL_API_KEY")
	refusal := decode[wireSessionRefusal](t, body)
	if status != http.StatusConflict || refusal.Code != "REQUEST_PENDING" || refusal.RequestID != created.RequestID ||
		!refusal.ThisSession || refusal.SessionID != nil || refusal.Reason != ownerProxyReason {
		t.Fatalf("unnamed session's overlapping request = %d %s, want 409 naming its own unnamed request %s", status, body, created.RequestID)
	}
}

// wireRequestRead is what GET /v1/requests/{id} answers of who made a request and for what.
type wireRequestRead struct {
	State            string  `json:"state"`
	SessionID        *string `json:"session_id"`
	SessionIDEscaped bool    `json:"session_id_escaped"`
	Reason           string  `json:"reason"`
	Secrets          []struct {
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

// TestAnIllFormedSessionNameIsRefusedAtEnrolmentAndEscapedWhereStored: a launcher's enrolment
// that states a name holding U+202E, a format character that writes nothing visible and can change
// how a terminal or log viewer shows the text around it, is refused 400 SESSION_INVALID, as the
// token exchange refuses such a name. A session whose enrollment holds such a name all the same,
// written before enrolment refused it, asks twice for one secret with no session_id of its own:
// the second ask is refused 409 REQUEST_PENDING as this session's, and both the answer's
// session_id and its error show the name Go-quoted in ASCII, never the raw character.
func TestAnIllFormedSessionNameIsRefusedAtEnrolmentAndEscapedWhereStored(t *testing.T) {
	t.Parallel()
	const name = "session\u202eb"
	const shown = `"session\u202eb"`
	ts := newTestServer(t)
	box, key := ts.mintLauncherCredential(t, testApprover, "example-host-one")
	status, body := ts.launcher(t, key, box, http.MethodPost, "/v1/enrollments", map[string]any{
		"kind": "session", "runtime_id": uuid.NewString(), "thumbprint": thumbprintOf(t, newSigningKey(t)), "session_id": name,
	})
	if code := decode[struct {
		Code string `json:"code"`
	}](t, body).Code; status != http.StatusBadRequest || code != "SESSION_INVALID" {
		t.Fatalf("an enrolment stating %q = %d %s, want 400 SESSION_INVALID", name, status, body)
	}
	caller := signInSession{enrolled: ts.enrolSession(t, launcherLogin{id: box, key: key}, "session-b")}
	if _, err := ts.Store.Pool.Exec(context.Background(), `update enrollments set session_id = $1 where id = $2`, name, caller.id); err != nil {
		t.Fatal(err)
	}
	status, body = ts.askFor(t, caller, 600, ownerProxyReason, "DEEL_API_KEY")
	created := decode[wireCreateRequestResponse](t, body)
	if status != http.StatusOK || created.State != "pending" || created.RecordID == nil {
		t.Fatalf("the first request = %d %s, want it pending on a record", status, body)
	}
	status, body = ts.askFor(t, caller, 900, ownerProxyReason, "DEEL_API_KEY")
	refusal := decode[wireSessionRefusal](t, body)
	if status != http.StatusConflict || refusal.Code != "REQUEST_PENDING" || refusal.RequestID != created.RequestID || !refusal.ThisSession {
		t.Fatalf("the second request = %d %s, want 409 REQUEST_PENDING naming %s as this session's", status, body, created.RequestID)
	}
	if refusal.SessionID == nil || *refusal.SessionID != shown || !strings.Contains(refusal.Error, shown) {
		t.Errorf("the refusal names the session %v in session_id and says %q, want %s in both", refusal.SessionID, refusal.Error, shown)
	}
	if strings.ContainsRune(string(body), '\u202e') {
		t.Errorf("the refusal's body holds U+202E: %s", body)
	}
	status, body = ts.readAs(t, caller.enrolled, created.RequestID)
	if read := decode[wireRequestRead](t, body); status != http.StatusOK || read.SessionID == nil || *read.SessionID != shown || !read.SessionIDEscaped {
		t.Errorf("GET /v1/requests/%s = %d %s, want session_id %s marked as escaped", created.RequestID, status, body, shown)
	}
	if strings.ContainsRune(string(body), '\u202e') {
		t.Errorf("the request read's body holds U+202E: %s", body)
	}
}

// TestAPersonsPodSessionNameIsShownAsItIs: a person's pod's session name, pod/<UID>, which the
// broker makes itself and every writer stores, is shown as it is in the 409 REQUEST_PENDING
// answer and in GET /v1/requests/{id}, with no quotes: the escaping is for names no writer takes.
func TestAPersonsPodSessionNameIsShownAsItIs(t *testing.T) {
	t.Parallel()
	const name = "pod/0f7d3c2a-5b1e-4c2d-9a8b-7e6f5d4c3b2a"
	ts := newTestServer(t)
	box, key := ts.mintLauncherCredential(t, testApprover, "example-host-one")
	caller := signInSession{enrolled: ts.enrolSession(t, launcherLogin{id: box, key: key}, "session-b")}
	if _, err := ts.Store.Pool.Exec(context.Background(), `update enrollments set session_id = $1 where id = $2`, name, caller.id); err != nil {
		t.Fatal(err)
	}
	status, body := ts.askFor(t, caller, 600, ownerProxyReason, "DEEL_API_KEY")
	created := decode[wireCreateRequestResponse](t, body)
	if status != http.StatusOK || created.State != "pending" {
		t.Fatalf("the first request = %d %s, want it pending", status, body)
	}
	status, body = ts.askFor(t, caller, 900, ownerProxyReason, "DEEL_API_KEY")
	if refusal := decode[wireSessionRefusal](t, body); status != http.StatusConflict || refusal.SessionID == nil || *refusal.SessionID != name || !strings.Contains(refusal.Error, "session "+name+" ") {
		t.Errorf("the second request = %d %s, want 409 naming the session %s as it is", status, body, name)
	}
	status, body = ts.readAs(t, caller.enrolled, created.RequestID)
	if read := decode[wireRequestRead](t, body); status != http.StatusOK || read.SessionID == nil || *read.SessionID != name || read.SessionIDEscaped {
		t.Errorf("GET /v1/requests/%s = %d %s, want session_id %s as it is and not marked escaped", created.RequestID, status, body, name)
	}
}

func TestRequestDiagnosticsDoNotDiscloseTitlesForClaimedSessionIDs(t *testing.T) {
	t.Parallel()
	const foreignID = "unrelated-session"
	const foreignTitle = "private registry entry"
	ts := newTestServer(t)
	box, key := ts.mintLauncherCredential(t, testApprover, "example-host-one")
	signIn := ts.enrolSession(t, launcherLogin{id: box, key: key}, "")
	status, body := ts.askFor(t, signInSession{signIn, foreignID}, 600, ownerProxyReason, "DEEL_API_KEY")
	created := decode[wireCreateRequestResponse](t, body)
	if status != http.StatusOK || created.State != "pending" {
		t.Fatalf("create request = %d %s, want 200 pending", status, body)
	}
	noTitle := func(route string, body []byte) {
		t.Helper()
		// Inspect the wire JSON, not the response structs above: they ignore extra fields.
		dec := json.NewDecoder(bytes.NewReader(body))
		for {
			token, err := dec.Token()
			if err == io.EOF {
				return
			}
			if err != nil {
				t.Fatalf("%s returned invalid JSON: %v", route, err)
			}
			if text, ok := token.(string); ok && (text == "session_title" || text == "title" || strings.Contains(text, foreignTitle)) {
				t.Errorf("%s disclosed a title for the claimed session id: %s", route, body)
				return
			}
		}
	}
	status, body = ts.askFor(t, signInSession{signIn, foreignID}, 900, "read the invoices", "DEEL_API_KEY")
	refusal := decode[wireSessionRefusal](t, body)
	if status != http.StatusConflict || refusal.Code != "REQUEST_PENDING" || refusal.RequestID != created.RequestID ||
		refusal.SessionID == nil || *refusal.SessionID != foreignID || refusal.Reason != ownerProxyReason || !refusal.ThisSession {
		t.Fatalf("pending refusal = %d %s, want 409 with the claimed session ID and reason but no title", status, body)
	}
	noTitle("REQUEST_PENDING", body)

	status, body = ts.readAs(t, signIn, created.RequestID)
	read := decode[wireRequestRead](t, body)
	if status != http.StatusOK || read.State != "pending" || read.SessionID == nil ||
		*read.SessionID != foreignID || read.Reason != ownerProxyReason {
		t.Fatalf("request status = %d %s, want 200 pending with the claimed id and reason", status, body)
	}
	noTitle("request status", body)
}
