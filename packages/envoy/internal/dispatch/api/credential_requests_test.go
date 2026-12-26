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
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testport"
)

const credentialTestAccountToken = "dispatch-account-token"

func accountTokenFile(t testing.TB, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		t.Fatalf("write the token file: %v", err)
	}
	return path
}

func newCredentialTestHandler(t *testing.T, brokerURL string) http.Handler {
	t.Helper()
	tokenFile := ""
	if brokerURL != "" {
		tokenFile = accountTokenFile(t, credentialTestAccountToken)
	}
	return newCredentialTestHandlerReading(t, brokerURL, tokenFile)
}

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

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // captureLog replaces the default logger.
func TestEveryBrokerRouteNotesTheActingAgentWhereItActs(t *testing.T) {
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
		withoutBroker    string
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
		{http.MethodPut, "/api/v2/credential-requests/rec1/state", map[string]any{"state": "dismissed"}, true, ""},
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

type credentialRelay struct {
	route   string
	headers http.Header
}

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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestCredentialRouteWithAnUnreadableAccountTokenNamesDispatchsOwnCredential(t *testing.T) {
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

func TestTheGrantsListAnswersFeatureOffWithNoBroker(t *testing.T) {
	t.Parallel()
	handler := newCredentialTestHandler(t, "")
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/credential-grants", map[string]any{}, "alice")
	answer := decodeBody[struct {
		Code string `json:"code"`
	}](t, response)
	if response.Code != http.StatusNotFound || answer.Code != "FEATURE_OFF" {
		t.Fatalf("GET /api/v1/credential-grants with no broker: status=%d body=%s, want 404 FEATURE_OFF", response.Code, response.Body.String())
	}
}

func TestBothVersionsRelayADispatchSignInsScopesAlike(t *testing.T) {
	t.Parallel()
	const (
		recordID    = "rec1"
		code        = "ABCD-1234"
		lookupRoute = "POST /v1/machine-logins/lookup"
		without     = `{"approver":"alice","code":"ABCD-1234"}`
		withPerson  = `{"approver":"alice","code":"ABCD-1234","scopes":["person"]}`
		withEmpty   = `{"approver":"alice","code":"ABCD-1234","scopes":[]}`
	)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			for _, tc := range []struct {
				name, state, initial string
				scopes               []string
				wantBody, wantCode   string
				wantStatus           int
				v2Only               bool
			}{
				{"approval with scopes", "approved", "pending", []string{"person"}, withPerson, "", http.StatusOK, false},
				{"approval with an empty scopes list", "approved", "pending", []string{}, withEmpty, "", http.StatusOK, false},
				{"approval without scopes", "approved", "pending", nil, without, "SCOPES_REQUIRED", http.StatusBadRequest, false},
				{"denial ignores scopes", "denied", "pending", []string{"person"}, without, "", http.StatusOK, false},
				{"repeat approval with scopes reaches the broker", "approved", "approved", []string{"person"}, withPerson, "RECORD_TERMINAL", http.StatusConflict, true},
				{"repeat denial ignores scopes", "denied", "denied", []string{"person"}, "", "", http.StatusOK, true},
			} {
				if tc.v2Only && version != "v2" {
					continue
				}
				t.Run(tc.name, func(t *testing.T) {
					action := "approve"
					if tc.state == "denied" {
						action = "deny"
					}
					brokerRoute := "POST /v1/credential-requests/" + recordID + "/" + action
					var mu sync.Mutex
					state := tc.initial
					var bodies []string
					broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						mu.Lock()
						defer mu.Unlock()
						switch route := r.Method + " " + r.URL.Path; route {
						case lookupRoute:
							WriteJSON(w, http.StatusOK, map[string]any{
								"record_id": recordID, "kind": "launcher_credential", "state": state,
								"approver": "alice", "dispatch_scopes": []string{"person"},
							})
						case brokerRoute:
							raw, err := io.ReadAll(r.Body)
							if err != nil {
								t.Errorf("read broker decision: %v", err)
								w.WriteHeader(http.StatusBadRequest)
								return
							}
							bodies = append(bodies, string(raw))
							var input struct {
								Scopes *[]string `json:"scopes"`
							}
							if err := json.Unmarshal(raw, &input); err != nil {
								t.Errorf("decode broker decision: %v", err)
								w.WriteHeader(http.StatusBadRequest)
								return
							}
							switch {
							case state != "pending":
								WriteJSON(w, http.StatusConflict, errorBody{Code: "RECORD_TERMINAL", Error: "the record is already decided"})
							case action == "approve" && input.Scopes == nil:
								WriteJSON(w, http.StatusBadRequest, errorBody{Code: "SCOPES_REQUIRED", Error: "scopes are required for a Dispatch sign-in"})
							case action == "deny" && input.Scopes != nil:
								WriteJSON(w, http.StatusBadRequest, errorBody{Code: "SCOPES_ON_DENIAL", Error: "a denial takes no scopes"})
							default:
								state = tc.state
								WriteJSON(w, http.StatusOK, map[string]string{"state": state})
							}
						default:
							t.Errorf("unexpected broker request %s", route)
							w.WriteHeader(http.StatusNotFound)
						}
					}))
					testcleanup.Add(t, broker.Close)
					handler := newCredentialTestHandler(t, broker.URL)
					method, path := http.MethodPost, "/api/v1/credential-requests/"+recordID+"/"+action
					body := map[string]any{"code": code}
					if tc.scopes != nil {
						body["scopes"] = tc.scopes
					}
					if version == "v2" {
						method, path = http.MethodPut, "/api/v2/credential-requests/"+recordID+"/state"
						body["state"] = tc.state
					}
					response := dispatchRequest(t, handler, method, path, body, "Alice")
					if response.Code != tc.wantStatus {
						t.Fatalf("%s %s = %d %s, want %d", method, path, response.Code, response.Body.String(), tc.wantStatus)
					}
					if tc.wantCode != "" {
						if got := decodeBody[errorBody](t, response).Code; got != tc.wantCode {
							t.Fatalf("code = %q, want %q", got, tc.wantCode)
						}
					} else if version == "v2" {
						record := decodeBody[wire.RecordResponse](t, response)
						if record.RecordID != recordID || record.State != tc.state {
							t.Fatalf("record = %q in state %q, want %q in state %q", record.RecordID, record.State, recordID, tc.state)
						}
					}
					mu.Lock()
					defer mu.Unlock()
					if tc.wantBody == "" {
						if len(bodies) != 0 {
							t.Fatalf("broker received %v, want no decision", bodies)
						}
					} else if len(bodies) != 1 || bodies[0] != tc.wantBody {
						t.Fatalf("broker received %v, want [%s]", bodies, tc.wantBody)
					}
				})
			}
		})
	}
}
