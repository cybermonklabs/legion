package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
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
					req = postJSON(route.path, callerTestBody)
					if row.bearer != "" {
						req.Header.Set("Authorization", "Bearer "+row.bearer)
					}
				}
				// The role is not accepted from these senders. On publish, the topic is invalid;
				// a verified broker token is refused first because the body names a different session.
				status, outcome := http.StatusBadRequest, "invalid_request"
				if route.line == "listener send" || row.credential == "broker" {
					status, outcome = http.StatusForbidden, "capability_refused"
				}
				want := map[string]any{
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
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	held := sessionAnswer("ses_held_caller_record", "held-caller@example.com", caller.JKT())
	held.Held = true
	broker.Says(heldToken, held)
	auth := listenerAPIAuth{token: shared, brokers: listenerBrokerTokens(t, broker)}

	rows := []struct {
		name, bearer, body, contentType string
		starting, held                  bool
		status                          int
		outcome, credential             string
	}{
		{name: "startup", bearer: shared, starting: true, status: http.StatusServiceUnavailable, outcome: "starting"},
		{name: "wrong bearer", bearer: "bad-caller-token-not-for-the-log", status: http.StatusUnauthorized, outcome: "auth_refused"},
		{name: "held broker token", held: true, status: http.StatusUnauthorized, outcome: "auth_refused"},
		{name: "wrong content type", bearer: shared, contentType: "text/plain", status: http.StatusUnsupportedMediaType, outcome: "auth_refused"},
		{name: "malformed JSON", bearer: shared, body: strings.TrimSuffix(callerTestBody, "}"), status: http.StatusBadRequest, outcome: "invalid_request", credential: "shared_token"},
	}
	seen := make(map[string]bool)
	for _, route := range callerTestRoutes {
		for _, row := range rows {
			t.Run(route.line+"/"+row.name, func(t *testing.T) {
				body := row.body
				if body == "" {
					body = callerTestBody
				}
				var req *http.Request
				if row.held {
					req = brokerTokenRequest(t, caller, http.MethodPost, route.path, heldToken, body)
				} else {
					req = postJSON(route.path, body)
					req.Header.Set("Authorization", "Bearer "+row.bearer)
				}
				if row.contentType != "" {
					req.Header.Set("Content-Type", row.contentType)
				}
				want := map[string]any{
					"credential": row.credential, "principal": "", "status": float64(row.status), "outcome": row.outcome,
					"source": "", "source_session": "", "event_id": "",
				}
				if route.line == "listener send" {
					want["role"], want["target_session"] = "", ""
				} else {
					want["topic"] = ""
				}
				assertMessageCallerRecord(t, req, route.line, auth, row.starting, seen, want)
			})
		}
	}
}

func assertMessageCallerRecord(t *testing.T, req *http.Request, line string, auth listenerAPIAuth, starting bool, seen map[string]bool, want map[string]any) {
	t.Helper()
	logs := &logtest.Buffer{}
	auth.logger = logging.NewWithWriter("test", logs)
	met := metrics.New()
	auth.requests = newListenerRequests(met)
	gate := newStartingGate("v1", auth.logger)
	auth.route = gate.route
	if !starting {
		mux := http.NewServeMux()
		d := &listenerDeps{}
		mux.HandleFunc("/v1/messages/send", sendHandler(d, auth.logger))
		mux.HandleFunc("/v1/messages/publish", publishHandler(d, auth.logger))
		gate.open(mux)
	}
	req.Host = "127.0.0.1:9020"
	req.RemoteAddr = callerTestPeer
	req.Header.Set("X-Forwarded-For", "203.0.113.252")
	req.Header.Set("X-Request-ID", callerTestID)
	response := httptest.NewRecorder()
	v1API(auth, gate).ServeHTTP(response, req)
	if float64(response.Code) != want["status"] {
		t.Fatalf("%s answered %d, want %v: %s", req.URL.Path, response.Code, want["status"], response.Body)
	}
	// Take only caller records. The startup gate and auth keep their diagnostic logs.
	rec := soleRecord(t, logs.Lines(`"msg":"listener send"`)+"\n"+logs.Lines(`"msg":"listener publish"`))
	want["msg"], want["route"], want["peer"] = line, req.URL.Path, callerTestPeer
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
	} else if len(series) != 1 || series[[2]string{credential, req.URL.Path}] != 1 {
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
