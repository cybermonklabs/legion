package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testport"
)

const (
	callerTestMessage = "caller-message-not-for-the-log"
	callerTestPayload = "caller-payload-not-for-the-log"
	callerTestPeer    = "198.51.100.7:41412"
	callerTestID      = "not-a-server-request-id"
	callerTestBody    = `{"source":"agent","source_session":"ses_claimed_in_body","role":"example-reviewer","target_session":"ses_target","topic":"not-a-notification","message":"` + callerTestMessage + `","payload":"` + callerTestPayload + `"}`
)

var callerTestRoutes = []struct {
	path, line string
}{
	{"/v1/messages/send", "listener send"},
	{"/v1/messages/publish", "listener publish"},
}

func TestMessageCallerRecordsEveryAdmittedCredential(t *testing.T) {
	t.Parallel()
	const shared = "shared-caller-token-not-for-the-log"
	const brokerSample = "caller-record-broker-fixture"
	const brokerSession = "ses_verified_at_broker"
	cluster := newClusterIssuer(t)
	google := newGoogleStandIn(t, listenerGoogleAccount)
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	broker.Says(brokerSample, sessionAnswer(brokerSession, "caller@example.com", caller.JKT()))
	closed := listenerAPIAuth{token: shared, verifier: cluster.verifier, google: google.identities, brokers: listenerBrokerTokens(t, broker)}
	open := listenerAPIAuth{}

	rows := []struct {
		credential, principal string
		auth                  listenerAPIAuth
		bearer                string
		dpop                  bool
	}{
		{credential: "shared_token", auth: closed, bearer: shared},
		{credential: "oidc", auth: closed, bearer: cluster.token(t, listenerListedSubject), principal: listenerListedSubject},
		{credential: "google", auth: closed, bearer: google.token(t, listenerGoogleAccount, true, listenerGoogleAudience), principal: listenerGoogleAccount},
		{credential: "broker", auth: closed, dpop: true, principal: brokerSession},
		{credential: "none", auth: open},
		{credential: "none_broker_token", auth: open, dpop: true},
	}
	seen := make(map[string]bool)
	for _, route := range callerTestRoutes {
		for _, row := range rows {
			t.Run(route.line+"/"+row.credential, func(t *testing.T) {
				var req *http.Request
				if row.dpop {
					req = brokerTokenRequest(t, caller, http.MethodPost, route.path, brokerSample, callerTestBody)
				} else {
					req = postMessageCallerJSON(route.path, callerTestBody)
					if row.bearer != "" {
						req.Header.Set("Authorization", "Bearer "+row.bearer)
					}
				}
				req.RemoteAddr = callerTestPeer
				// The role is not accepted from these senders. On publish, the topic is invalid;
				// a verified broker token is refused first because the body names a different session.
				status, outcome := http.StatusBadRequest, "invalid_request"
				if route.line == "listener send" || row.credential == "broker" {
					status, outcome = http.StatusForbidden, "capability_refused"
				}
				want := map[string]any{
					"route":      route.path,
					"credential": row.credential, "principal": row.principal, "status": float64(status), "outcome": outcome,
					"source": "agent", "source_session": "ses_claimed_in_body", "event_id": "",
				}
				if route.line == "listener send" {
					want["role"], want["target_session"] = "example-reviewer", "ses_target"
				} else {
					want["topic"] = "not-a-notification"
				}
				assertMessageCallerRecord(t, req, route.line, row.auth, false, seen, want)
			})
		}
	}
}

func TestMessageCallerRecordsBeforeBodyDecode(t *testing.T) {
	t.Parallel()
	const shared = "rejected-caller-token-not-for-the-log"
	const heldToken = "held-caller-token-not-for-the-log"
	const unknownToken = "unknown-caller-token-not-for-the-log"
	const unconfirmedToken = "unconfirmed-caller-token-not-for-the-log"
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	held := sessionAnswer("ses_held_caller_record", "held-caller@example.com", caller.JKT())
	held.Held = true
	broker.Says(heldToken, held)
	broker.Says(unconfirmedToken, sessionAnswer("ses_unconfirmed_caller_record", "unconfirmed-caller@example.com", caller.JKT()))
	auth := listenerAPIAuth{token: shared, brokers: listenerBrokerTokens(t, broker)}
	unavailable := listenerAPIAuth{brokers: listenerBrokerTokensOver(t, "http://"+testport.Refused(t), &spentProofsInMemory{})}
	unconfirmed := listenerAPIAuth{brokers: auth.brokers, privateProjects: newPrivateProjects(logging.NewWithWriter("test", io.Discard))}

	rows := []struct {
		name, bearer, brokerToken, body, contentType string
		host, peer                                   string
		auth                                         listenerAPIAuth
		starting                                     bool
		status                                       int
		outcome, credential                          string
	}{
		{name: "startup", auth: auth, bearer: shared, starting: true, status: http.StatusServiceUnavailable, outcome: "starting"},
		{name: "wrong bearer", auth: auth, bearer: "bad-caller-token-not-for-the-log", status: http.StatusUnauthorized, outcome: "auth_refused"},
		{name: "held broker token", auth: auth, brokerToken: heldToken, status: http.StatusUnauthorized, outcome: "auth_refused"},
		{name: "wrong content type", auth: auth, bearer: shared, contentType: "text/plain", status: http.StatusUnsupportedMediaType, outcome: "invalid_request"},
		{name: "host refused by open listener", host: "unserved.example", status: http.StatusMisdirectedRequest, outcome: "invalid_request"},
		{name: "broker unreachable", auth: unavailable, brokerToken: unknownToken, status: http.StatusServiceUnavailable, outcome: "auth_unavailable"},
		{name: "private projects unconfirmed", auth: unconfirmed, brokerToken: unconfirmedToken, status: http.StatusServiceUnavailable, outcome: "private_projects_unconfirmed"},
		{name: "malformed JSON", auth: auth, bearer: shared, body: strings.TrimSuffix(callerTestBody, "}"), status: http.StatusBadRequest, outcome: "invalid_request", credential: "shared_token"},
	}
	seen := make(map[string]bool)
	for _, route := range callerTestRoutes {
		wantBeforeDecode := func(status int, outcome, credential string) map[string]any {
			want := map[string]any{
				"route": route.path, "credential": credential, "principal": "", "status": float64(status), "outcome": outcome,
				"source": "", "source_session": "", "event_id": "",
			}
			if route.line == "listener send" {
				want["role"], want["target_session"] = "", ""
			} else {
				want["topic"] = ""
			}
			return want
		}
		for _, row := range rows {
			t.Run(route.line+"/"+row.name, func(t *testing.T) {
				body := row.body
				if body == "" {
					body = callerTestBody
				}
				var req *http.Request
				if row.brokerToken != "" {
					req = brokerTokenRequest(t, caller, http.MethodPost, route.path, row.brokerToken, body)
				} else {
					req = postMessageCallerJSON(route.path, body)
					if row.bearer != "" {
						req.Header.Set("Authorization", "Bearer "+row.bearer)
					}
				}
				if row.host != "" {
					req.Host = row.host
				}
				req.RemoteAddr = callerTestPeer
				if row.peer != "" {
					req.RemoteAddr = row.peer
				}
				if row.contentType != "" {
					req.Header.Set("Content-Type", row.contentType)
				}
				assertMessageCallerRecord(t, req, route.line, row.auth, row.starting, seen, wantBeforeDecode(row.status, row.outcome, row.credential))
			})
		}
		t.Run(route.line+"/broker rate limited", func(t *testing.T) {
			// Two introspections an address on a clock that does not move, so no bucket refills
			// between two requests however slowly the box runs them.
			frozen := time.Now()
			limited := listenerAPIAuth{privateProjects: allPublicView(), brokers: listenerBrokerTokensOver(t, broker.Server.URL, &spentProofsInMemory{}, func(options *ciphertoken.Options) {
				options.AddressLimit = ratelimit.Limit{Every: time.Hour, Burst: 2}
				options.Now = func() time.Time { return frozen }
			})}
			request := func() *http.Request {
				req := brokerTokenRequest(t, caller, http.MethodPost, route.path, unknownToken, callerTestBody)
				req.RemoteAddr = callerTestPeer
				return req
			}
			// The fixture allows two checks from the same address before it refuses the next.
			for range 2 {
				response, _, _ := serveMessageCallerRequest(request(), limited, false)
				if response.Code != http.StatusUnauthorized {
					t.Fatalf("first two broker checks: got %d, want 401: %s", response.Code, response.Body)
				}
			}
			assertMessageCallerRecord(t, request(), route.line, limited, false, seen, wantBeforeDecode(http.StatusTooManyRequests, "auth_rate_limited", ""))
		})
	}
}

func TestMessageCallerRecordRouteSelection(t *testing.T) {
	t.Parallel()
	const shared = "route-selection-fixture"
	auth := listenerAPIAuth{token: shared}
	for _, row := range []struct {
		name, path, route, line string
		status                  int
		authorized              bool
	}{
		{"send/escaped segment", "/v1/%6dessages/send", "/v1/messages/send", "listener send", http.StatusBadRequest, true},
		{"send/escaped segment refused before handler", "/v1/%6dessages/send", "/v1/messages/send", "listener send", http.StatusUnauthorized, false},
		{"send/escaped slash", "/v1/messages%2Fsend", "/v1/", "", http.StatusNotFound, true},
		{"publish/escaped segment", "/v1/%6dessages/publish", "/v1/messages/publish", "listener publish", http.StatusBadRequest, true},
		{"publish/escaped segment refused before handler", "/v1/%6dessages/publish", "/v1/messages/publish", "listener publish", http.StatusUnauthorized, false},
		{"publish/escaped slash", "/v1/messages%2Fpublish", "/v1/", "", http.StatusNotFound, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			req := postMessageCallerJSON(row.path, "{")
			req.RemoteAddr = callerTestPeer
			credential := ""
			if row.authorized {
				req.Header.Set("Authorization", "Bearer "+shared)
				credential = "shared_token"
			}
			response, logs, met := serveMessageCallerRequest(req, auth, false)
			if response.Code != row.status {
				t.Fatalf("%s answered %d, want %d: %s", row.path, response.Code, row.status, response.Body)
			}
			series := requestSeries(t, met)
			if row.authorized {
				if len(series) != 1 || series[[2]string{credential, row.route}] != 1 {
					t.Errorf("request metrics = %v, want one %s request on %s", series, credential, row.route)
				}
			} else if len(series) != 0 {
				t.Errorf("a request refused before admission was counted: %v", series)
			}
			lines := messageCallerLines(logs)
			if row.line != "" {
				assertRecordFields(t, soleRecord(t, lines), map[string]any{
					"msg": row.line, "route": row.route, "status": float64(row.status), "credential": credential,
				})
			} else if strings.TrimSpace(lines) != "" {
				t.Errorf("the v1 catch-all emitted a message caller record:\n%s", lines)
			}
		})
	}
}

func postMessageCallerJSON(path, body string) *http.Request {
	req := postJSON(path, body)
	req.Host = "127.0.0.1:9020"
	return req
}

func serveMessageCallerRequest(req *http.Request, auth listenerAPIAuth, starting bool) (*httptest.ResponseRecorder, *logtest.Buffer, *metrics.Registry) {
	logs := &logtest.Buffer{}
	auth.logger = logging.NewWithWriter("test", logs)
	if auth.privateProjects == nil {
		// The view of envoy_private_projects of a listener over no bucket of its own, which v1API
		// requires of every auth it builds /v1 over and the routes read through their delivery.
		auth.privateProjects = allPublicView()
	}
	met := metrics.New()
	auth.requests = newListenerRequests(met)
	gate := newStartingGate("v1", auth.logger)
	auth.route = gate.route
	if !starting {
		routes := http.NewServeMux()
		registerV1Routes(routes, &listenerDeps{delivery: &listenerDeliveryHandlerConfig{privateProjects: auth.privateProjects}}, "test", auth.logger)
		gate.open(routes)
	}
	req.Header.Set("X-Forwarded-For", "203.0.113.252")
	req.Header.Set("X-Request-ID", callerTestID)
	mux := http.NewServeMux()
	v1 := v1API(auth, gate)
	mux.Handle("/v1", v1)
	mux.Handle("/v1/", v1)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, req)
	return response, logs, met
}

// Take only caller records. The startup gate and auth keep their diagnostic logs.
func messageCallerLines(logs *logtest.Buffer) string {
	return logs.Lines(`"msg":"listener send"`) + "\n" + logs.Lines(`"msg":"listener publish"`)
}

func assertMessageCallerRecord(t *testing.T, req *http.Request, line string, auth listenerAPIAuth, starting bool, seen map[string]bool, want map[string]any) {
	t.Helper()
	response, logs, met := serveMessageCallerRequest(req, auth, starting)
	if float64(response.Code) != want["status"] {
		t.Fatalf("%s answered %d, want %v: %s", req.URL.Path, response.Code, want["status"], response.Body)
	}
	rec := soleRecord(t, messageCallerLines(logs))
	want["msg"], want["peer"] = line, req.RemoteAddr
	assertRecordFields(t, rec, want)
	id, _ := rec["request_id"].(string)
	if id == "" || id == callerTestID || seen[id] {
		t.Fatalf("request_id = %q, want a unique ID generated by the server", id)
	}
	seen[id] = true
	requireNoCallerPayload(t, rec, callerTestMessage, callerTestPayload)
	_, token, _ := strings.Cut(req.Header.Get("Authorization"), " ")
	for name, value := range map[string]string{"token": token, "proof": req.Header.Get("DPoP")} {
		if value != "" && strings.Contains(logs.String(), value) {
			t.Errorf("listener logs contain the request's %s", name)
		}
	}
	series := requestSeries(t, met)
	credential := want["credential"].(string)
	if credential == "" {
		if len(series) != 0 {
			t.Errorf("unadmitted request was counted: %v", series)
		}
	} else if len(series) != 1 || series[[2]string{credential, want["route"].(string)}] != 1 {
		t.Errorf("metric labels do not match the caller record: %v", series)
	}
}

func requireNoCallerPayload(t *testing.T, record map[string]any, words ...string) {
	t.Helper()
	for _, key := range []string{"message", "payload", "payload_summary", "payload_ref"} {
		if _, found := record[key]; found {
			t.Errorf("caller record has a %q field", key)
		}
	}
	line, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("encode the caller record: %v", err)
	}
	for _, text := range words {
		if text != "" && strings.Contains(string(line), text) {
			t.Error("caller record contains message text")
		}
	}
}
