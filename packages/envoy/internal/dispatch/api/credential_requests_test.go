// credential_requests_test.go is the unit layer: a fake broker (httptest.Server) proves the
// proxy's own logic — FEATURE_OFF, approver=me resolution and its refusal, the approver Dispatch
// names on every decision, and status/body forwarding both ways — without a real broker.
// contract_test.go is what proves a real broker's handlers round-trip through these same routes.
package api

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api/unreadablekeysettest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testport"
)

// credentialTestAccountToken stands in for Dispatch's own projected ServiceAccount token: what
// the fake broker sees it present, since no fake verifies one.
const credentialTestAccountToken = "dispatch-account-token"

// accountTokenFile writes token to a file of the test's own directory, as a pod's projected
// token volume holds it, and answers the path the client reads its bearer from.
func accountTokenFile(t testing.TB, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		t.Fatalf("write the token file: %v", err)
	}
	return path
}

// newCredentialTestHandler mounts the real routes with AgentSecrets pointed at brokerURL ("" to
// leave the feature off) on a server of its own, holding the people alice and bob and the shared
// agent token "agent-token", that configures nothing else. A test that needs the relay beside
// another of newTestServer's options - the route tour, or the broker token verifier
// (broker_token_approve_test.go) - sets testServerOptions.agentSecretsURL instead.
func newCredentialTestHandler(t *testing.T, brokerURL string) http.Handler {
	t.Helper()
	tokenFile := ""
	if brokerURL != "" {
		tokenFile = accountTokenFile(t, credentialTestAccountToken)
	}
	return newCredentialTestHandlerReading(t, brokerURL, tokenFile)
}

// newCredentialTestHandlerReading is newCredentialTestHandler with the client reading its bearer
// from tokenFile, for a test of a token file Dispatch cannot read.
func newCredentialTestHandlerReading(t *testing.T, brokerURL, tokenFile string) http.Handler {
	t.Helper()
	database := storetest.Open(t)
	documentService := docs.New(docs.Deps{
		Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: 20 * time.Millisecond,
	})
	testcleanup.Add(t, func() { _ = documentService.Shutdown(t.Context()) })
	seedPeople(t, database, "alice", "bob")
	depsInput := DepsInput{
		Store:       database,
		Identity:    headerIdentity(database),
		AgentTokens: sharedAgentTokens(t, "agent-token"),
		ServerURL:   "https://dispatch.example",
		Docs:        documentService,
		Events:      events.NewBroker(),
	}
	if brokerURL != "" {
		depsInput.AgentSecretsURL = brokerURL
		depsInput.AgentSecretsTokenFile = tokenFile
	}
	deps, err := NewDeps(depsInput)
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	testcleanup.Add(t, Register(mux, t.Context(), deps).Wait)
	return mux
}

// featureOffRoutes is every credential route that answers 404 FEATURE_OFF without a broker: all of
// /api/v1's but its pending list, which answers null (TestListCredentialPendingWithAndWithoutABroker),
// and /api/v2's, its pending list among them, so a client tells a Dispatch with no
// broker from one with nothing waiting. body is what the route is sent, {} where it is nil; a
// state is sent one its union takes, since the decoder refuses any other before the handler runs.
var featureOffRoutes = []struct {
	method, path string
	body         any
}{
	{http.MethodPost, "/api/v1/credential-requests/rec1/approve", nil},
	{http.MethodPost, "/api/v1/credential-requests/rec1/deny", nil},
	{http.MethodPost, "/api/v1/credential-requests/rec1/dismiss", nil},
	{http.MethodPost, "/api/v1/credential-requests/machine-lookup", nil},
	{http.MethodGet, "/api/v1/credential-grants", nil},
	{http.MethodPost, "/api/v1/credential-grants/grant1/revoke", nil},
	{http.MethodGet, "/api/v1/machine-logins", nil},
	{http.MethodPost, "/api/v1/machine-logins/cred1/revoke", nil},
	{http.MethodGet, "/api/v1/signins", nil},
	{http.MethodPost, "/api/v1/signins/signin1/revoke", nil},
	{http.MethodGet, "/api/v2/credential-requests", nil},
	{http.MethodPut, "/api/v2/credential-requests/rec1/state", map[string]any{"state": "approved", "code": "ABCD-1234"}},
	{http.MethodPut, "/api/v2/credential-requests/rec1/state", map[string]any{"state": "dismissed"}},
	{http.MethodPost, "/api/v2/machine-login-lookups", map[string]any{"code": "ABCD-1234"}},
	{http.MethodGet, "/api/v2/credential-grants", nil},
	{http.MethodDelete, "/api/v2/credential-grants/grant1", nil},
	{http.MethodGet, "/api/v2/machine-logins", nil},
	{http.MethodDelete, "/api/v2/machine-logins/cred1", nil},
	{http.MethodGet, "/api/v2/me/signins", nil},
	{http.MethodDelete, "/api/v2/me/signins/signin1", nil},
}

func TestCredentialRoutesAnswerFeatureOffWithNilClient(t *testing.T) {
	t.Parallel()
	handler := newCredentialTestHandler(t, "")
	for _, route := range featureOffRoutes {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			body := route.body
			if body == nil {
				body = map[string]any{}
			}
			response := dispatchRequest(t, handler, route.method, route.path, body, "alice")
			if response.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want 404: %s", response.Code, response.Body.String())
			}
			answer := decodeBody[struct {
				Code string `json:"code"`
			}](t, response)
			if answer.Code != "FEATURE_OFF" {
				t.Fatalf("code = %q, want FEATURE_OFF", answer.Code)
			}
		})
	}
}

func TestEveryBrokerRouteNotesTheActingAgentWhereItActs(t *testing.T) {
	// Not parallel: captureLog replaces the default logger.
	var brokerCalls atomic.Int32
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		brokerCalls.Add(1)
		WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))
	testcleanup.Add(t, broker.Close)
	configured := newCredentialTestHandler(t, broker.URL)
	unconfigured := newCredentialTestHandler(t, "")
	configuredToken := mintPersonalToken(t, configured, "alice", actingTokenName, nil).Token
	unconfiguredToken := mintPersonalToken(t, unconfigured, "alice", actingTokenName, nil).Token
	code := map[string]any{"code": "ABCD-1234"}
	for _, route := range []struct {
		method, path     string
		body             any
		notesActingAgent bool
		withoutBroker    string // successful body; empty means FEATURE_OFF
	}{
		{http.MethodPost, "/api/v1/credential-requests/rec1/approve", code, true, ""},
		{http.MethodPost, "/api/v1/credential-requests/rec1/deny", code, true, ""},
		{http.MethodPost, "/api/v1/credential-requests/rec1/dismiss", nil, true, ""},
		{http.MethodPost, "/api/v1/credential-requests/machine-lookup", code, true, ""},
		{http.MethodGet, "/api/v1/credential-grants?approver=me", nil, false, ""},
		{http.MethodPost, "/api/v1/credential-grants/grant1/revoke", nil, true, ""},
		{http.MethodGet, "/api/v1/machine-logins", nil, false, ""},
		{http.MethodPost, "/api/v1/machine-logins/cred1/revoke", nil, true, ""},
		{http.MethodGet, "/api/v1/signins", nil, false, ""},
		{http.MethodPost, "/api/v1/signins/signin1/revoke", nil, true, ""},
		{http.MethodGet, "/api/v1/credential-requests?approver=me", nil, false, "null"},
		{http.MethodGet, "/api/v1/credentials/capabilities", nil, false, `{"machine_code_page":false,"dispatch_sign_in":false}`},
		{http.MethodGet, "/api/v2/credential-requests", nil, false, ""},
		{http.MethodPut, "/api/v2/credential-requests/rec1/state", map[string]any{"state": "approved"}, true, ""},
		{http.MethodPost, "/api/v2/machine-login-lookups", code, true, ""},
		{http.MethodGet, "/api/v2/credential-grants", nil, false, ""},
		{http.MethodDelete, "/api/v2/credential-grants/grant1", nil, true, ""},
		{http.MethodGet, "/api/v2/machine-logins", nil, false, ""},
		{http.MethodDelete, "/api/v2/machine-logins/cred1", nil, true, ""},
		{http.MethodGet, "/api/v2/me/signins", nil, false, ""},
		{http.MethodDelete, "/api/v2/me/signins/signin1", nil, true, ""},
	} {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			logged := captureLog(t)
			separator := "?"
			if strings.Contains(route.path, "?") {
				separator = "&"
			}
			target := route.path + separator + "session=" + actingSession
			calls := brokerCalls.Load()
			on := agentRequest(t, configured, route.method, target, route.body, configuredToken)
			if on.Code != http.StatusOK && on.Code != http.StatusNoContent {
				t.Fatalf("with broker: status = %d, want success: %s", on.Code, on.Body.String())
			}
			if got := brokerCalls.Load() - calls; got != 1 {
				t.Fatalf("with broker: %d broker calls, want 1", got)
			}

			off := agentRequest(t, unconfigured, route.method, target, route.body, unconfiguredToken)
			if route.withoutBroker == "" {
				want := errorBody{Code: "FEATURE_OFF", Error: "agent-secrets is not configured on this Dispatch"}
				if off.Code != http.StatusNotFound || decodeBody[errorBody](t, off) != want {
					t.Fatalf("without broker: status = %d, body = %s, want 404 %+v", off.Code, off.Body.String(), want)
				}
			} else if body := strings.TrimSpace(off.Body.String()); off.Code != http.StatusOK || body != route.withoutBroker {
				t.Fatalf("without broker: status = %d, body = %s, want 200 %s", off.Code, body, route.withoutBroker)
			}

			lines := accessLines(t, logged)
			if len(lines) != 2 {
				t.Fatalf("access log = %q, want one line per request", lines)
			}
			want := []string{"caller_kind=token", "caller=alice"}
			if route.notesActingAgent {
				want = []string{"caller_kind=session", "caller=" + actingSession, "credential=token:alice"}
			}
			for i, line := range lines {
				for _, field := range want {
					if !strings.Contains(line+" ", " "+field+" ") {
						t.Fatalf("request %d: access line %q does not carry %q", i+1, line, field)
					}
				}
			}
		})
	}
}

// Every page reads the pending list, since the Needs-you badge counts it, and a Dispatch with no
// broker is an ordinary deployment: its list answers 200 null, never the 404 a browser logs as a
// failed request, while the request is held to the same human caller and `approver=me` as one a
// broker would answer.
func TestListCredentialPendingWithAndWithoutABroker(t *testing.T) {
	t.Parallel()
	t.Run("without a broker", func(t *testing.T) {
		handler := newCredentialTestHandler(t, "")
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/credential-requests?approver=me", nil, "alice")
		if response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != "null" {
			t.Fatalf("pending list = %d %s, want 200 null", response.Code, response.Body.String())
		}
		refused := dispatchRequest(t, handler, http.MethodGet, "/api/v1/credential-requests?approver=bob", nil, "alice")
		if refused.Code != http.StatusBadRequest || decodeBody[struct {
			Code string `json:"code"`
		}](t, refused).Code != "APPROVER_ME_ONLY" {
			t.Fatalf("approver=bob = %d %s, want 400 APPROVER_ME_ONLY", refused.Code, refused.Body.String())
		}
		agent := agentRequest(t, handler, http.MethodGet, "/api/v1/credential-requests?approver=me", nil, "agent-token")
		if agent.Code != http.StatusForbidden {
			t.Fatalf("agent bearer = %d %s, want 403", agent.Code, agent.Body.String())
		}
	})
	t.Run("with a broker", func(t *testing.T) {
		rig := newFakeBrokerRig(t)
		rig.bodyByRoute["GET /v1/pending"] = `{"pending":[]}`
		handler := newCredentialTestHandler(t, rig.server.URL)
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/credential-requests?approver=me", nil, "alice")
		if response.Code != http.StatusOK || response.Body.String() != `{"pending":[]}` {
			t.Fatalf("pending list = %d %s, want the broker's 200 body verbatim", response.Code, response.Body.String())
		}
		if rig.calls != 1 {
			t.Fatalf("broker was called %d times, want 1", rig.calls)
		}
	})
}

// fakeBrokerRig is a fake broker recording the last request it served, answering canned
// status/body pairs keyed by "METHOD path", each with the headers set for its route.
type fakeBrokerRig struct {
	server        *httptest.Server
	lastAuth      string
	lastQuery     string
	lastBody      string
	calls         int
	statusByRoute map[string]int
	bodyByRoute   map[string]string
	headerByRoute map[string]http.Header
	mu            sync.Mutex
	relays        []credentialRelay
}

// credentialRelay records one call the fake broker saw.
type credentialRelay struct {
	route   string
	headers http.Header
}

// relaysSince reads the broker calls made since a snapshot of its call count.
func (rig *fakeBrokerRig) relaysSince(before int) []credentialRelay {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return append([]credentialRelay(nil), rig.relays[before:]...)
}

func newFakeBrokerRig(t *testing.T) *fakeBrokerRig {
	t.Helper()
	rig := &fakeBrokerRig{statusByRoute: map[string]int{}, bodyByRoute: map[string]string{}, headerByRoute: map[string]http.Header{}}
	rig.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rig.calls++
		rig.lastAuth = r.Header.Get("Authorization")
		rig.lastQuery = r.URL.RawQuery
		body, _ := io.ReadAll(r.Body)
		rig.lastBody = string(body)
		key := r.Method + " " + r.URL.Path
		rig.mu.Lock()
		rig.relays = append(rig.relays, credentialRelay{route: key, headers: r.Header.Clone()})
		rig.mu.Unlock()
		status, ok := rig.statusByRoute[key]
		if !ok {
			status = http.StatusOK
		}
		responseBody, ok := rig.bodyByRoute[key]
		if !ok {
			responseBody = `{"ok":true}`
		}
		w.Header().Set("Content-Type", "application/json")
		for name, values := range rig.headerByRoute[key] {
			w.Header()[name] = values
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(responseBody))
	}))
	testcleanup.Add(t, rig.server.Close)
	return rig
}

// The pending list relays the broker's answer untouched, a secret request's approve_url among its
// rows. That link is the broker's, and Dispatch adds nothing to it.
func TestCredentialRouteForwardsBrokerSuccessBodyAndAuth(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, brokerRoute, dispatchPath, body string
	}{
		{
			"the pending list", "GET /v1/pending", "/api/v1/credential-requests?approver=me",
			`{"pending":[{"record_id":"rec1","kind":"agent_secret","approve_url":"https://secrets.example.com/approve/rec1"}]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newFakeBrokerRig(t)
			rig.bodyByRoute[tc.brokerRoute] = tc.body
			handler := newCredentialTestHandler(t, rig.server.URL)

			response := dispatchRequest(t, handler, http.MethodGet, tc.dispatchPath, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200: %s", response.Code, response.Body.String())
			}
			if response.Body.String() != tc.body {
				t.Fatalf("body = %s, want the broker's body verbatim", response.Body.String())
			}
			if rig.lastAuth != "Bearer "+credentialTestAccountToken {
				t.Fatalf("broker saw Authorization = %q, want Dispatch's own ServiceAccount token", rig.lastAuth)
			}
		})
	}
}

// A secret request is decided on the broker's page alone, so the broker refuses Dispatch's approve
// or deny of one; the browser gets that refusal, and the page it names, exactly as the broker sent it.
func TestCredentialRouteForwardsBrokerErrorStatusAndBodyVerbatim(t *testing.T) {
	t.Parallel()
	refusal := `{"code":"DECIDE_ON_BROKER_PAGE","error":"decide it at https://secrets.example.com/approve/rec1","approve_url":"https://secrets.example.com/approve/rec1"}`
	for _, action := range []string{"approve", "deny"} {
		t.Run(action, func(t *testing.T) {
			rig := newFakeBrokerRig(t)
			rig.statusByRoute["POST /v1/credential-requests/rec1/"+action] = http.StatusForbidden
			rig.bodyByRoute["POST /v1/credential-requests/rec1/"+action] = refusal
			handler := newCredentialTestHandler(t, rig.server.URL)

			response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/credential-requests/rec1/"+action,
				map[string]any{}, "alice")
			if response.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403: %s", response.Code, response.Body.String())
			}
			if response.Body.String() != refusal {
				t.Fatalf("body = %s, want the broker's error body verbatim", response.Body.String())
			}
		})
	}
}

// TestACredentialRouteRelaysTheBrokersRetryAfter: the broker answers 503 ISSUER_UNAVAILABLE,
// asking for a wait, when it could not check Dispatch's own account token because the key set of
// that token's issuer could not be read. The page gets the broker's answer whole: its 503, its
// body and its Retry-After, a wait past a minute included, so it does not ask again sooner than
// the broker asked. The stand-in replays the broker's own answer, captured from its server
// (unreadablekeysettest).
func TestACredentialRouteRelaysTheBrokersRetryAfter(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, retryAfter string }{
		{"the broker's 503 asking 5 s", "5"},
		{"the broker's 503 asking 90 s", "90"},
	} {
		t.Run(row.name, func(t *testing.T) {
			outage := unreadablekeysettest.Read(t).JSONRoute.Asking(row.retryAfter)
			rig := newFakeBrokerRig(t)
			const route = "GET /v1/pending"
			rig.statusByRoute[route] = outage.Status
			rig.bodyByRoute[route] = string(outage.Body)
			rig.headerByRoute[route] = http.Header{"Content-Type": {outage.ContentType}, "Retry-After": {outage.RetryAfter}}
			handler := newCredentialTestHandler(t, rig.server.URL)

			response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/credential-requests?approver=me", nil, "alice")
			if response.Code != http.StatusServiceUnavailable || response.Header().Get("Retry-After") != row.retryAfter || response.Body.String() != string(outage.Body) {
				t.Fatalf("the pending list = %d, Retry-After %q, %s; want the broker's 503 with Retry-After %s and its body %s",
					response.Code, response.Header().Get("Retry-After"), response.Body.String(), row.retryAfter, outage.Body)
			}
		})
	}
}

func TestCredentialRouteRelaysRequestBodyVerbatim(t *testing.T) {
	t.Parallel()
	rig := newFakeBrokerRig(t)
	handler := newCredentialTestHandler(t, rig.server.URL)

	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/credential-requests/machine-lookup",
		map[string]any{"code": "ABCD-1234"}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", response.Code, response.Body.String())
	}
	if rig.lastBody != `{"code":"ABCD-1234"}` {
		t.Fatalf("broker saw body %q, want the request body byte-identical", rig.lastBody)
	}
}

// A relay's body is read under the write limit's deadline as every write's is (holdWriteLimit,
// deadlinedBody), and a read that deadline cut is answered as the drain answers it on every route,
// 503 BODY_STALLED in place of the 400 the read's failure makes (drainingWriter), which tells the
// caller to send the body again. A relay that answered every failed read 413 REQUEST_TOO_LARGE
// would tell a caller whose link stalled that its few bytes were too many, and leave the drain
// nothing to replace. The broker is never asked. The stall is waited out under an idle deadline of
// a second, as the other stalled bodies' tests wait theirs out
// (TestARebuildWhoseBodyStallsIsAnsweredBodyStalledAtItsIdleDeadline).
func TestACredentialRelayWhoseBodyStallsIsAnsweredBodyStalled(t *testing.T) {
	t.Parallel()
	rig := newFakeBrokerRig(t)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{agentSecretsURL: rig.server.URL})
	served.readIdleLimit = time.Second
	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	header := http.Header{}
	header.Set("Content-Type", "application/json")
	header.Set("X-Dispatch-User", "alice")
	body := []byte(`{"code":"ABCD-1234"}`)
	const part = 4
	stalled := sendPartOfBody(t, server.Listener.Addr().String(), "/api/v1/credential-requests/machine-lookup", header, len(body), body[:part])
	refused, refusal := stalled.answer()
	if refused.StatusCode != http.StatusServiceUnavailable || refusalCode(refusal) != apicode.BodyStalled.V1Name() {
		t.Fatalf("a relay whose %d-byte body stopped after %d bytes was answered %d %s, want 503 %s",
			len(body), part, refused.StatusCode, refusal, apicode.BodyStalled.V1Name())
	}
	if rig.calls != 0 {
		t.Fatalf("the broker was asked %d times for a relay whose body never arrived, want none", rig.calls)
	}
}

// machineCredentialRelays drives all seven broker calls that decide or look up a credential.
// The v2 state change uses a code, so it reads the record before and after deciding it.
func machineCredentialRelays(id, code, action string) []struct {
	method, path string
	body         any
	relays       []string
} {
	path := "/credential-requests/" + id
	brokerLookup := "POST /v1/machine-logins/lookup"
	brokerDecision := "POST /v1" + path + "/"
	state := "approved"
	if action == "deny" {
		state = "denied"
	}
	lookupBody := map[string]string{"code": code}
	return []struct {
		method, path string
		body         any
		relays       []string
	}{
		{http.MethodPost, "/api/v1/credential-requests/machine-lookup", lookupBody, []string{brokerLookup}},
		{http.MethodPost, "/api/v1" + path + "/approve", lookupBody, []string{brokerDecision + "approve"}},
		{http.MethodPost, "/api/v1" + path + "/deny", lookupBody, []string{brokerDecision + "deny"}},
		{http.MethodPost, "/api/v2/machine-login-lookups", lookupBody, []string{brokerLookup}},
		{http.MethodPut, "/api/v2" + path + "/state", map[string]string{"state": state, "code": code}, []string{brokerLookup, brokerDecision + action, brokerLookup}},
	}
}

func TestEachBrokerCallOfTheCredentialRoutesCarriesTheBrowserHeaderForTheBrowserAlone(t *testing.T) {
	t.Parallel()
	broker, rig := newCredentialRelayRig(t)
	id := strings.Repeat("a", 64)
	broker.bodyByRoute["POST /v1/machine-logins/lookup"] = `{"record_id":"` + id + `","state":"pending"}`
	personal := personalTokenOwnedBy(t, rig.database, brokerTestPerson, model.ScopePerson, model.ScopeApprove)
	caller := newBrokerCaller(t)
	const proxyToken = "proxy-approve-token"
	rig.broker.Says(proxyToken, approveOnlyAnswer(caller.jkt))
	for _, action := range []string{"approve", "deny"} {
		for _, row := range machineCredentialRelays(id, "ABCD-2345", action) {
			for _, kind := range []string{"browser", "personal token", "approve-only token", "personal token with a client header", "approve-only token with a client header"} {
				t.Run(kind+" "+row.method+" "+row.path+" ("+action+")", func(t *testing.T) {
					var request *http.Request
					switch {
					case strings.HasPrefix(kind, "personal token"):
						request = brokerRequest(t, row.method, row.path, row.body, "Bearer "+personal, "")
					case strings.HasPrefix(kind, "approve-only token"):
						request = caller.presenting(t, row.method, row.path, proxyToken, row.body)
					default:
						request = withPerson(brokerRequest(t, row.method, row.path, row.body, "", ""), brokerTestPerson)
					}
					if strings.Contains(kind, "client header") {
						request.Header.Set(strings.ToLower(wire.HeaderApproverBrowser), "true")
					}
					before := broker.calls
					response := rig.serve(request)
					if response.Code != http.StatusOK {
						t.Fatalf("Dispatch = %d %s, want 200", response.Code, response.Body.String())
					}
					relays := broker.relaysSince(before)
					if len(relays) != len(row.relays) {
						t.Fatalf("broker saw %d relays, want %v", len(relays), row.relays)
					}
					for i, relay := range relays {
						values := relay.headers.Values(wire.HeaderApproverBrowser)
						if relay.route != row.relays[i] {
							t.Errorf("relay %d reached %s, want %s", i, relay.route, row.relays[i])
						}
						if kind == "browser" && (len(values) != 1 || values[0] != "true") {
							t.Errorf("relay %d to %s saw browser header %q, want [true]", i, relay.route, values)
						} else if kind != "browser" && len(values) != 0 {
							t.Errorf("relay %d to %s saw browser header %q for a token, want no header", i, relay.route, values)
						}
					}
				})
			}
		}
	}
}

func TestTheBrowserHeaderLeavesAnOlderBrokersDecisionsWorking(t *testing.T) {
	t.Parallel()
	const invalidLookup, invalidDecision = "INVALID_LOOKUP", "INVALID_DECISION"
	id := strings.Repeat("b", 64)
	// This is the old broker's complete decision body. It has no browser flag.
	type oldDecision struct {
		Approver string    `json:"approver"`
		Code     *string   `json:"code"`
		Scopes   *[]string `json:"scopes"`
	}
	for _, dispatchSignIn := range []bool{false, true} {
		name := "machine login"
		if dispatchSignIn {
			name = "Dispatch sign-in"
		}
		t.Run(name, func(t *testing.T) {
			broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				lookup := r.URL.Path == "/v1/machine-logins/lookup"
				var input any = &oldDecision{}
				code := invalidDecision
				if lookup {
					input, code = &wire.MachineLookupRequest{}, invalidLookup
				}
				decoder := json.NewDecoder(r.Body)
				decoder.DisallowUnknownFields()
				if err := decoder.Decode(input); err != nil {
					WriteJSON(w, http.StatusBadRequest, map[string]string{"code": code})
					return
				}
				if r.Header.Get(wire.HeaderApproverBrowser) != "true" {
					t.Error("the legacy broker saw no browser header")
				}
				answer := map[string]any{"record_id": id, "kind": "launcher_credential", "state": "pending"}
				if dispatchSignIn {
					answer["dispatch_scopes"] = []string{"person"}
				}
				WriteJSON(w, http.StatusOK, answer)
			}))
			testcleanup.Add(t, broker.Close)
			handler := newCredentialTestHandler(t, broker.URL)
			for _, row := range machineCredentialRelays(id, "ABCD-2345", "deny") {
				body := row.body
				if dispatchSignIn && strings.HasSuffix(row.path, "/approve") {
					body = map[string]any{"code": "ABCD-2345", "scopes": []string{"person"}}
				}
				response := dispatchRequest(t, handler, row.method, row.path, body, "alice")
				if response.Code != http.StatusOK {
					t.Errorf("%s %s = %d %s, want 200 from the strict broker", row.method, row.path, response.Code, response.Body.String())
				}
			}
			for path, code := range map[string]string{
				"/v1/machine-logins/lookup":                  invalidLookup,
				"/v1/credential-requests/" + id + "/approve": invalidDecision,
				"/v1/credential-requests/" + id + "/deny":    invalidDecision,
			} {
				body := bytes.NewBufferString(`{"code":"ABCD-2345","approver_browser":true}`)
				resp, err := broker.Client().Post(broker.URL+path, "application/json", body)
				if err != nil {
					t.Fatal(err)
				}
				var refusal refusalAnswer
				err = json.NewDecoder(resp.Body).Decode(&refusal)
				resp.Body.Close()
				if err != nil || resp.StatusCode != http.StatusBadRequest || refusal.Code != code {
					t.Errorf("%s with an extra body member = %d %+v (%v), want 400 %s", path, resp.StatusCode, refusal, err, code)
				}
			}
		})
	}
}

func TestTheSignInListsPassApproveThrough(t *testing.T) {
	t.Parallel()
	broker := newFakeBrokerRig(t)
	const body = `{"signins":[{"signin_id":"confirmed","approve":true},{"signin_id":"ordinary","approve":false}]}`
	broker.bodyByRoute["GET /v1/person-signins"] = body
	handler := newCredentialTestHandler(t, broker.server.URL)
	for path, list := range map[string]string{"/api/v1/signins": "signins", "/api/v2/me/signins": "items"} {
		t.Run(path, func(t *testing.T) {
			response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
			type signIn struct {
				ID      string `json:"signin_id"`
				Approve *bool  `json:"approve"`
			}
			answer := decodeBody[struct {
				SignIns []signIn `json:"signins"`
				Items   []signIn `json:"items"`
			}](t, response)
			got := answer.Items
			if list == "signins" {
				got = answer.SignIns
			}
			if response.Code != http.StatusOK || len(got) != 2 ||
				got[0].ID != "confirmed" || got[0].Approve == nil || !*got[0].Approve ||
				got[1].ID != "ordinary" || got[1].Approve == nil || *got[1].Approve {
				t.Fatalf("%s = %d %s, want both sign-ins with their respective approve values", path, response.Code, response.Body.String())
			}
			if list == "signins" && response.Body.String() != body {
				t.Fatalf("v1 sign-ins = %s, want the broker body verbatim", response.Body.String())
			}
		})
	}
}

// TestDecisionsNameTheCallerNeverTheBrowsersApprover pins the one thing Dispatch adds to a
// decision: the broker trusts the approver field on its listed caller's word, so approve, deny,
// dismiss and revoke must send the login Dispatch's own session resolved, canonical lowercase, and
// forward a machine login's typed code — never an approver, or anything else, the browser put in
// its body. A dismissal reads no body at all, so it sends the approver alone whatever the browser
// sent.
// Approval of a Dispatch sign-in forwards the scopes the browser selected; a denial forwards none,
// whatever the browser sent, since a denial grants nothing.
func TestDecisionsNameTheCallerNeverTheBrowsersApprover(t *testing.T) {
	t.Parallel()
	browserBody := map[string]any{"approver": "bob", "code": "ABCD-1234", "assertion": map[string]string{"id": "x"}}
	browserScopes := map[string]any{"approver": "bob", "code": "ABCD-1234", "scopes": []string{"person"}, "assertion": map[string]string{"id": "x"}}
	for _, tc := range []struct {
		path     string
		body     any
		wantBody string
	}{
		{"/api/v1/credential-requests/rec1/approve", browserBody, `{"approver":"alice","code":"ABCD-1234"}`},
		{"/api/v1/credential-requests/rec1/approve", browserScopes, `{"approver":"alice","code":"ABCD-1234","scopes":["person"]}`},
		{"/api/v1/credential-requests/rec1/deny", browserBody, `{"approver":"alice","code":"ABCD-1234"}`},
		{"/api/v1/credential-requests/rec1/deny", browserScopes, `{"approver":"alice","code":"ABCD-1234"}`},
		{"/api/v1/credential-requests/rec1/approve", nil, `{"approver":"alice"}`},
		{"/api/v1/credential-requests/rec1/dismiss", browserBody, `{"approver":"alice"}`},
		{"/api/v1/credential-requests/rec1/dismiss", nil, `{"approver":"alice"}`},
		{"/api/v1/credential-grants/grant1/revoke", browserBody, `{"approver":"alice"}`},
		{"/api/v1/machine-logins/cred1/revoke", browserBody, `{"approver":"alice"}`},
	} {
		t.Run(tc.path, func(t *testing.T) {
			rig := newFakeBrokerRig(t)
			handler := newCredentialTestHandler(t, rig.server.URL)
			response := dispatchRequest(t, handler, http.MethodPost, tc.path, tc.body, "Alice")
			if response.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", response.Code, response.Body.String())
			}
			if rig.lastBody != tc.wantBody {
				t.Fatalf("broker saw body %s, want %s", rig.lastBody, tc.wantBody)
			}
		})
	}
}

func TestCredentialRouteTransportFailureIsAgentSecretsUnavailable(t *testing.T) {
	t.Parallel()
	// Nothing listens at the broker's port, and the test holds it, so every call is a transport
	// failure (testport.Refused).
	handler := newCredentialTestHandler(t, "http://"+testport.Refused(t))

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/credential-grants?approver=me", nil, "alice")
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503: %s", response.Code, response.Body.String())
	}
	body := decodeBody[struct {
		Code string `json:"code"`
	}](t, response)
	if body.Code != "AGENT_SECRETS_UNAVAILABLE" {
		t.Fatalf("code = %q, want AGENT_SECRETS_UNAVAILABLE", body.Code)
	}
}

// A token file Dispatch cannot read stops the call before the broker is asked, so the answer
// names Dispatch's own credential, never the unreachable broker 503 AGENT_SECRETS_UNAVAILABLE
// would send the operator to, and the one log line it writes names the setting that holds the
// file and why it could not be read, never the path: the path here is a made-up token, as one
// pasted where the path goes would be.
func TestCredentialRouteWithAnUnreadableAccountTokenNamesDispatchsOwnCredential(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault).
	rig := newFakeBrokerRig(t)
	const pasted = "madeUpAccountToken0123456789abcdef"
	missing := filepath.Join(t.TempDir(), pasted)
	handler := newCredentialTestHandlerReading(t, rig.server.URL, missing)
	logs := &storetest.LockedLog{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/credential-grants?approver=me", nil, "alice")
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500: %s", response.Code, response.Body.String())
	}
	body := decodeBody[struct {
		Code string `json:"code"`
	}](t, response)
	if body.Code != "AGENT_SECRETS_ACCOUNT_TOKEN_UNREADABLE" {
		t.Fatalf("code = %q, want AGENT_SECRETS_ACCOUNT_TOKEN_UNREADABLE", body.Code)
	}
	if rig.lastAuth != "" {
		t.Fatalf("the broker was called with Authorization %q, want no call at all", rig.lastAuth)
	}
	// The request's own access-log line is not the record this test is about.
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if !strings.Contains(line, `msg="`+accesslog.Message+`"`) {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "level=ERROR") || !strings.Contains(lines[0], "setting=DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE") ||
		!strings.Contains(lines[0], `reason="it does not exist"`) || strings.Contains(logs.String(), pasted[:10]) {
		t.Fatalf("logged %q, want one ERROR line naming the setting and why, and no part of the path, beside the access line", logs.String())
	}
}

// The list asks the broker for the caller's own records in both states, the pending ones and the
// expired ones nobody has dismissed, on every call: the browser's URL names neither, and a state
// the browser does add narrows nothing.
func TestListCredentialPendingResolvesApproverMeToCallerCanonicalLogin(t *testing.T) {
	t.Parallel()
	rig := newFakeBrokerRig(t)
	handler := newCredentialTestHandler(t, rig.server.URL)

	for _, target := range []string{"/api/v1/credential-requests?approver=me", "/api/v1/credential-requests?approver=me&state=pending"} {
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "Alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status = %d: %s", target, response.Code, response.Body.String())
		}
		if want := "approver=alice&state=pending&state=expired"; rig.lastQuery != want {
			t.Fatalf("GET %s: broker saw query %q, want %s", target, rig.lastQuery, want)
		}
	}
}

func TestListCredentialGrantsResolvesApproverMeToCallerCanonicalLogin(t *testing.T) {
	t.Parallel()
	rig := newFakeBrokerRig(t)
	handler := newCredentialTestHandler(t, rig.server.URL)

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/credential-grants?approver=me", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", response.Code, response.Body.String())
	}
	if rig.lastQuery != "approver=alice" {
		t.Fatalf("broker saw query %q, want approver=alice", rig.lastQuery)
	}
}

func TestApproverLiteralOtherValueIsRejectedBeforeReachingTheBroker(t *testing.T) {
	t.Parallel()
	rig := newFakeBrokerRig(t)
	handler := newCredentialTestHandler(t, rig.server.URL)

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/credential-requests?approver=bob", nil, "alice")
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", response.Code, response.Body.String())
	}
	body := decodeBody[struct {
		Code string `json:"code"`
	}](t, response)
	if body.Code != "APPROVER_ME_ONLY" {
		t.Fatalf("code = %q, want APPROVER_ME_ONLY", body.Code)
	}
	if rig.calls != 0 {
		t.Fatalf("broker was called %d times, want 0: a literal approver must never reach it", rig.calls)
	}
}

// A sign-in belongs to one person, so the two routes that read and end one must name that person
// from Dispatch's own session and never from the browser, exactly as every decision does.
func TestSignInRoutesNameTheCallerNeverTheBrowser(t *testing.T) {
	t.Parallel()
	t.Run("the list asks for the caller's own sign-ins", func(t *testing.T) {
		rig := newFakeBrokerRig(t)
		handler := newCredentialTestHandler(t, rig.server.URL)
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/signins", nil, "Alice")
		if response.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", response.Code, response.Body.String())
		}
		if rig.lastQuery != "person=alice" {
			t.Fatalf("broker saw query %q, want person=alice", rig.lastQuery)
		}
	})
	t.Run("the revoke names the caller whatever the browser sends", func(t *testing.T) {
		rig := newFakeBrokerRig(t)
		handler := newCredentialTestHandler(t, rig.server.URL)
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/signins/signin1/revoke",
			map[string]any{"person": "bob"}, "Alice")
		if response.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", response.Code, response.Body.String())
		}
		if rig.lastBody != `{"person":"alice"}` {
			t.Fatalf(`broker saw body %s, want {"person":"alice"}`, rig.lastBody)
		}
	})
}

// One person must reach none of another's sign-ins, and the two halves of that sit in different
// places: the list is held to the caller by the person Dispatch names, and the revoke by the
// broker, which answers a sign-in of anybody else as an unknown id. This drives both against a
// broker that behaves as the real one does.
func TestOnePersonReachesNoneOfAnothersSignIns(t *testing.T) {
	t.Parallel()
	signIns := map[string]string{"signin-alice": "alice", "signin-bob": "bob"}
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/v1/person-signins" {
			rows := ""
			for id, owner := range signIns {
				if owner == r.URL.Query().Get("person") {
					rows = `{"signin_id":"` + id + `","machine":"fleet","thumbprint":"abc",` +
						`"created_at":"2026-11-01T00:00:00Z","last_used_at":"2026-11-02T00:00:00Z"}`
				}
			}
			_, _ = w.Write([]byte(`{"signins":[` + rows + `]}`))
			return
		}
		id, under := strings.CutPrefix(r.URL.Path, "/v1/person-signins/")
		id, revokes := strings.CutSuffix(id, "/revoke")
		if r.Method != http.MethodPost || !under || !revokes {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","error":"no such route"}`))
			return
		}
		var body struct {
			Person string `json:"person"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if signIns[id] != body.Person {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","error":"no sign-in of that person has that id"}`))
			return
		}
		delete(signIns, id)
		_, _ = w.Write([]byte(`{"state":"revoked","tokens_ended":1}`))
	}))
	testcleanup.Add(t, broker.Close)
	handler := newCredentialTestHandler(t, broker.URL)

	listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/signins", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("alice's list: status = %d: %s", listed.Code, listed.Body.String())
	}
	if body := listed.Body.String(); !strings.Contains(body, "signin-alice") || strings.Contains(body, "signin-bob") {
		t.Fatalf("alice's list = %s, want hers alone", body)
	}

	refused := dispatchRequest(t, handler, http.MethodPost, "/api/v1/signins/signin-bob/revoke", nil, "alice")
	if refused.Code != http.StatusNotFound {
		t.Fatalf("alice revoking bob's sign-in: status = %d, want 404: %s", refused.Code, refused.Body.String())
	}
	if signIns["signin-bob"] != "bob" {
		t.Fatalf("bob's sign-in was revoked by alice")
	}

	own := dispatchRequest(t, handler, http.MethodPost, "/api/v1/signins/signin-alice/revoke", nil, "alice")
	if own.Code != http.StatusOK {
		t.Fatalf("alice revoking her own sign-in: status = %d: %s", own.Code, own.Body.String())
	}
	if _, still := signIns["signin-alice"]; still {
		t.Fatalf("alice's own revoke did not reach the broker")
	}
}

// The capability route is Dispatch's relay of one fact out of the broker's RFC 8414 metadata, so
// it has to follow that document, cost the broker one read however many pages ask, answer for a
// Dispatch with no broker at all, and keep the page rather than lose it when the broker cannot
// be read. What a lapsed window does with a broker that has stopped answering is the client's
// own test (internal/dispatch/cipher).
func TestCredentialCapabilitiesFollowTheBrokersMetadata(t *testing.T) {
	t.Parallel()
	const metadata = "GET /.well-known/oauth-authorization-server"
	type answer struct {
		MachineCodePage bool `json:"machine_code_page"`
		DispatchSignIn  bool `json:"dispatch_sign_in"`
	}
	ask := func(t *testing.T, handler http.Handler) answer {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/credentials/capabilities", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", response.Code, response.Body.String())
		}
		return decodeBody[answer](t, response)
	}

	t.Run("the broker serves the device grant and the Dispatch sign-in", func(t *testing.T) {
		rig := newFakeBrokerRig(t)
		rig.bodyByRoute[metadata] = `{"grant_types_supported":["refresh_token","urn:ietf:params:oauth:grant-type:device_code"],"scopes_supported":["machine","dispatch"]}`
		handler := newCredentialTestHandler(t, rig.server.URL)
		if got := ask(t, handler); got != (answer{MachineCodePage: true, DispatchSignIn: true}) {
			t.Fatalf("capabilities = %+v, want both: the metadata names the device code and the scope dispatch", got)
		}
		if got := ask(t, handler); !got.MachineCodePage || rig.calls != 1 {
			t.Fatalf("the broker was read %d times for two asks, want 1: the read is cached", rig.calls)
		}
	})
	t.Run("the broker serves the device grant and no Dispatch sign-in", func(t *testing.T) {
		rig := newFakeBrokerRig(t)
		rig.bodyByRoute[metadata] = `{"grant_types_supported":["refresh_token","urn:ietf:params:oauth:grant-type:device_code"],"scopes_supported":["machine"]}`
		if got := ask(t, newCredentialTestHandler(t, rig.server.URL)); got != (answer{MachineCodePage: true}) {
			t.Fatalf("capabilities = %+v, want the machine code page and no Dispatch sign-in: the metadata names no scope dispatch", got)
		}
	})
	t.Run("the broker serves no device grant", func(t *testing.T) {
		rig := newFakeBrokerRig(t)
		rig.bodyByRoute[metadata] = `{"grant_types_supported":["refresh_token","urn:ietf:params:oauth:grant-type:token-exchange"]}`
		if got := ask(t, newCredentialTestHandler(t, rig.server.URL)); got != (answer{}) {
			t.Fatalf("capabilities = %+v, want neither: the metadata names no device code", got)
		}
	})
	t.Run("no broker at all", func(t *testing.T) {
		if got := ask(t, newCredentialTestHandler(t, "")); got != (answer{}) {
			t.Fatalf("capabilities = %+v, want neither: no broker prints a code for anyone to type", got)
		}
	})
	t.Run("the broker cannot be read", func(t *testing.T) {
		if got := ask(t, newCredentialTestHandler(t, "http://"+testport.Refused(t))); got != (answer{MachineCodePage: true}) {
			t.Fatalf("capabilities = %+v, want the page kept and no sign-in offered: a page that vanishes on one failed read is worse than one that lingers", got)
		}
	})
	t.Run("a bearer is refused as every credential page is", func(t *testing.T) {
		rig := newFakeBrokerRig(t)
		handler := newCredentialTestHandler(t, rig.server.URL)
		response := agentRequest(t, handler, http.MethodGet, "/api/v1/credentials/capabilities", nil, "agent-token")
		if response.Code != http.StatusForbidden {
			t.Fatalf("agent bearer = %d %s, want 403", response.Code, response.Body.String())
		}
	})
}
