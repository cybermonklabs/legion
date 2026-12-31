package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	policyTestShared  = "policy-shared-token-marker"
	policyTestMessage = "policy-message-marker"
	policyTestPayload = "policy-payload-marker"
)

func policyEnv(value string) func(string) string {
	return func(name string) string {
		if name == legionKeyPolicyEnv {
			return value
		}
		return ""
	}
}

func TestCallerKeyPolicyDefaultsToObserve(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		value string
		want  legionKeyPolicy
	}{
		{"", legionKeyObserve},
		{"observe", legionKeyObserve},
		{"enforce", legionKeyEnforce},
	} {
		got, err := legionKeyPolicyFrom(policyEnv(row.value))
		if err != nil || got != row.want {
			t.Errorf("ENVOY_LEGION_KEY_POLICY=%q gives %q, %v; want %q", row.value, got, err, row.want)
		}
	}
	for _, value := range []string{"Enforce", " enforce", "strict", "off"} {
		if got, err := legionKeyPolicyFrom(policyEnv(value)); err == nil {
			t.Errorf("ENVOY_LEGION_KEY_POLICY=%q starts the listener in %q, want a refusal naming the values it takes", value, got)
		} else if !strings.Contains(err.Error(), "observe") || !strings.Contains(err.Error(), "enforce") {
			t.Errorf("ENVOY_LEGION_KEY_POLICY=%q is refused with %q, which does not name observe and enforce", value, err)
		}
	}
}

type policyCredential struct {
	kind, principal string
	daemon          bool
	request         func(t *testing.T, body string) *http.Request
	handler         http.Handler
}

var policyIssue atomic.Int64

func policyRole() string {
	return legionclaim.RoleToken("infra", fmt.Sprintf("INFRA-%d", 500000+policyIssue.Add(1)), "implementer")
}

type policyRig struct {
	deps    *listenerDeps
	client  *bus.Client
	routes  *http.ServeMux
	brokers *brokerTokens
	broker  *ciphertokentest.StubBroker
	caller  *ciphertokentest.Caller
	logs    *logtest.Buffer
}

func newPolicyRig(t *testing.T) *policyRig {
	t.Helper()
	base := callerKeyRig(t)
	tokens, broker := stubBrokerTokens(t, base.harness.client)
	logs := &logtest.Buffer{}
	routes := http.NewServeMux()
	registerV1Routes(routes, base.deps, "test-machine", logging.NewWithWriter("test-machine", logs))
	return &policyRig{deps: base.deps, client: base.harness.client, routes: routes, brokers: tokens, broker: broker, caller: ciphertokentest.NewCaller(t), logs: logs}
}

func policyMux(routes *http.ServeMux, auth listenerAPIAuth, logger *logging.Logger) http.Handler {
	auth.logger = logger
	auth.requests = newListenerRequests(metrics.New())
	gate := newStartingGate("v1", logger)
	auth.route = gate.route
	gate.open(routes)
	mux := http.NewServeMux()
	v1 := v1API(auth, gate)
	mux.Handle("/v1", v1)
	mux.Handle("/v1/", v1)
	return mux
}

func policyBearer(token string) func(*testing.T, string) *http.Request {
	return func(_ *testing.T, body string) *http.Request {
		request := postMessageCallerJSON("/v1/messages/publish", body)
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		return request
	}
}

func policyCredentials(t *testing.T, rig *policyRig, logger *logging.Logger) []policyCredential {
	t.Helper()
	const daemonToken, brokerToken = "policy-daemon-token-marker", "policy-broker-token-marker"
	rig.broker.Says(daemonToken, daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
	rig.broker.Says(brokerToken, sessionAnswer("ses_policy_broker", "ada@example.com", rig.caller.JKT()))
	cluster := newClusterIssuer(t)
	google := newGoogleStandIn(t, listenerGoogleAccount)
	brokers := policyMux(rig.routes, listenerAPIAuth{brokers: rig.brokers}, logger)
	broker := func(token string) func(*testing.T, string) *http.Request {
		return func(t *testing.T, body string) *http.Request {
			return brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/messages/publish", token, body)
		}
	}
	return []policyCredential{
		{kind: "broker", principal: "legion-daemon:INFRA", daemon: true, request: broker(daemonToken), handler: brokers},
		{kind: "broker", principal: "ses_policy_broker", request: broker(brokerToken), handler: brokers},
		{kind: "oidc", principal: listenerListedSubject, request: policyBearer(cluster.token(t, listenerListedSubject)),
			handler: policyMux(rig.routes, listenerAPIAuth{verifier: cluster.verifier}, logger)},
		{kind: "google", principal: listenerGoogleAccount, request: policyBearer(google.token(t, listenerGoogleAccount, true, listenerGoogleAudience)),
			handler: policyMux(rig.routes, listenerAPIAuth{google: google.identities}, logger)},
		{kind: "shared_token", request: policyBearer(policyTestShared), handler: policyMux(rig.routes, listenerAPIAuth{token: policyTestShared}, logger)},
		{kind: "none", request: policyBearer(""), handler: policyMux(rig.routes, listenerAPIAuth{}, logger)},
	}
}

func policyRecordLines(logs *logtest.Buffer) []string {
	written := strings.TrimSpace(logs.Lines(`"msg":"listener publish"`))
	if written == "" {
		return nil
	}
	return strings.Split(written, "\n")
}

type policyAnswer struct {
	status int
	body   []byte
	record map[string]any
}

func policyPublish(t *testing.T, logs *logtest.Buffer, credential policyCredential, fields map[string]any) policyAnswer {
	t.Helper()
	fields["message"], fields["payload"] = policyTestMessage, policyTestPayload
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	before := len(policyRecordLines(logs))
	recorder := httptest.NewRecorder()
	request := credential.request(t, string(body))
	credential.handler.ServeHTTP(recorder, request)
	_, token, _ := strings.Cut(request.Header.Get("Authorization"), " ")
	for _, secret := range []string{token, request.Header.Get("DPoP")} {
		if secret != "" && strings.Contains(logs.String(), secret) {
			t.Error("the listener's logs contain the request's token or proof")
		}
	}
	lines := policyRecordLines(logs)
	if len(lines) != before+1 {
		t.Fatalf("one publish wrote %d record lines, want one:\n%s", len(lines)-before, strings.Join(lines[before:], "\n"))
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(lines[before]), &record); err != nil {
		t.Fatalf("the record line is not JSON: %v\n%s", err, lines[before])
	}
	key, _ := fields["dedupe_key"].(string)
	requireNoCallerPayload(t, record, policyTestMessage, policyTestPayload, key)
	return policyAnswer{status: recorder.Code, body: recorder.Body.Bytes(), record: record}
}

func TestCallerKeyObservationAndEnforcementUseTheSameDecision(t *testing.T) {
	t.Parallel()
	for _, mode := range []struct {
		name, value string
		enforce     bool
	}{
		{"observe_unset", "", false},
		{"enforce", "enforce", true},
	} {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			rig := newPolicyRig(t)
			policy, err := legionKeyPolicyFrom(policyEnv(mode.value))
			if err != nil {
				t.Fatal(err)
			}
			rig.deps.legionKeyPolicy = policy
			rig.deps.keepRoleWithoutSourceSession = true
			logs := &logtest.Buffer{}
			logger := logging.NewWithWriter("test-machine", logs)
			client := rig.client
			state := callerKeyStateTopic(t)
			wantPolicy := "observe"
			if mode.enforce {
				wantPolicy = "enforce"
			}
			for _, credential := range policyCredentials(t, rig, logger) {
				name := credential.kind
				if credential.daemon {
					name = "daemon"
				}
				t.Run(name, func(t *testing.T) {
					for _, key := range callerKeyFamily() {
						for _, target := range []string{"held_role", "unheld_role", "state"} {
							topic, subject, accepted := state, state, http.StatusOK
							switch target {
							case "held_role":
								role, holder := policyRole(), callerKeyName()
								claimRoleFor(t, rig.deps.registry, rig.deps.sessions, holder, role, nil)
								topic, subject = contracts.RoleTopicPrefix+role, contracts.LegacyAgentSubject(holder)
							case "unheld_role":
								role := policyRole()
								topic, subject, accepted = contracts.RoleTopicPrefix+role, bus.KeptRoleSubject(role), http.StatusAccepted
							}
							what := strings.SplitN(key, ":", 2)[0] + " on " + target
							stored := storedForwards(t, client, subject)
							answer := policyPublish(t, logs, credential, map[string]any{"topic": topic, "dedupe_key": key})
							verdict, status, outcome, grew := "refuse", accepted, "accepted", uint64(1)
							if credential.daemon {
								verdict = "allow"
							} else if mode.enforce {
								status, outcome, grew = http.StatusForbidden, "capability_refused", 0
							}
							if answer.status != status {
								t.Fatalf("%s answered %d, want %d: %s", what, answer.status, status, answer.body)
							}
							if got := storedForwards(t, client, subject) - stored; got != grew {
								t.Fatalf("%s stored %d messages on %s, want %d", what, got, subject, grew)
							}
							want := map[string]any{
								"msg": "listener publish", "route": "/v1/messages/publish", "credential": credential.kind,
								"principal": credential.principal, "topic": topic, "status": float64(status), "outcome": outcome,
								"legion_key_policy": wantPolicy, "legion_key_verdict": verdict,
							}
							if status == http.StatusForbidden {
								want["event_id"] = ""
								var refusal struct {
									Expected []string `json:"expected"`
									Reason   string   `json:"reason"`
									Code     string   `json:"code"`
								}
								if err := json.Unmarshal(answer.body, &refusal); err != nil {
									t.Fatalf("%s: the refusal is not JSON: %v: %s", what, err, answer.body)
								}
								if len(refusal.Expected) != 1 || refusal.Expected[0] != "dedupe_key" || refusal.Reason != "" || refusal.Code != "" {
									t.Fatalf("%s was refused with %s, want the retryable APIError naming dedupe_key", what, answer.body)
								}
							}
							assertRecordFields(t, answer.record, want)
						}
					}
					for _, row := range []struct {
						name   string
						fields map[string]any
					}{
						{"ordinary", map[string]any{"dedupe_key": "ordinary-" + callerKeyName()}},
						{"legion_stall_idempotency", map[string]any{"idempotency_key": "legion-stall:" + callerKeyName()}},
					} {
						role, holder := policyRole(), callerKeyName()
						claimRoleFor(t, rig.deps.registry, rig.deps.sessions, holder, role, nil)
						row.fields["topic"] = contracts.RoleTopicPrefix + role
						answer := policyPublish(t, logs, credential, row.fields)
						if answer.status != http.StatusOK {
							t.Fatalf("%s answered %d, want 200: %s", row.name, answer.status, answer.body)
						}
						callerKeyCount(t, client, contracts.LegacyAgentSubject(holder), 1)
						for _, field := range []string{"legion_key_policy", "legion_key_verdict"} {
							if value, found := answer.record[field]; found {
								t.Fatalf("%s: a publish outside the daemon's family records %s %v", row.name, field, value)
							}
						}
					}
				})
			}
			for _, marker := range []string{policyTestShared, policyTestMessage, policyTestPayload, "policy-daemon-token-marker", "policy-broker-token-marker"} {
				if strings.Contains(logs.String()+rig.logs.String(), marker) {
					t.Errorf("the listener's logs hold %q", marker)
				}
			}
		})
	}
}

func TestRolePublishReplayRequiresTheDaemonAndAnOutboxKey(t *testing.T) {
	t.Parallel()
	rig := newPolicyRig(t)
	rig.deps.legionKeyPolicy = legionKeyEnforce
	logger := logging.NewWithWriter("test-machine", rig.logs)
	mux := policyMux(rig.routes, listenerAPIAuth{brokers: rig.brokers}, logger)
	const daemonToken, agentToken = "replay-daemon-token", "replay-agent-token"
	rig.broker.Says(daemonToken, daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
	rig.broker.Says(agentToken, sessionAnswer("ses_replay_sender", "ada@example.com", rig.caller.JKT()))
	holder := callerKeyName()
	claimRoleFor(t, rig.deps.registry, rig.deps.sessions, holder, policyRole(), nil)

	for _, tc := range []struct {
		name, token, sender, key string
		status                   int
	}{
		{"agent", agentToken, "ses_replay_sender", "legion-outbox:12", http.StatusForbidden},
		{"non-outbox key", daemonToken, "legion-daemon:INFRA", "ordinary", http.StatusBadRequest},
		{"daemon", daemonToken, "legion-daemon:INFRA", "legion-outbox:12", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := messageJSON(t, map[string]any{
				"target_session": holder, "connected_only": true, "source": "agent",
				"source_session": tc.sender, "dedupe_key": tc.key, "message": "the check failed",
				"payload": policyTestPayload,
			}, nil)
			answer := httptest.NewRecorder()
			request := brokerTokenRequest(t, rig.caller, http.MethodPost, listenerwire.ReplayRolePublishPath, tc.token, body)
			mux.ServeHTTP(answer, request)
			if answer.Code != tc.status {
				t.Fatalf("replay answered %d, want %d: %s", answer.Code, tc.status, answer.Body)
			}
		})
	}

	stored := storedPayloads(t, rig.client, contracts.LegacyAgentSubject(holder))
	if len(stored) != 1 || stored[0] != policyTestPayload {
		t.Fatalf("the stream holds %q, want only the daemon's replay", stored)
	}
}

const reservedKeyCapture = "../../../daemon/internal/notify/testdata/publish/403-reserved-key.json"

func TestCallerKeyReservedKeyAnswerIsTheCapturedFixture(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(reservedKeyCapture)
	if err != nil {
		t.Fatalf("read the captured answer: %v", err)
	}
	var capture struct {
		Request struct {
			Method     string            `json:"method"`
			Path       string            `json:"path"`
			Headers    map[string]string `json:"headers"`
			Body       json.RawMessage   `json:"body"`
			BodySHA256 string            `json:"body_sha256"`
		} `json:"request"`
		Response struct {
			Status  int               `json:"status"`
			Headers map[string]string `json:"headers"`
			Body    string            `json:"body"`
		} `json:"response"`
	}
	if err := json.Unmarshal(raw, &capture); err != nil {
		t.Fatalf("decode the captured answer: %v", err)
	}
	var body bytes.Buffer
	if err := json.Compact(&body, capture.Request.Body); err != nil {
		t.Fatalf("compact the captured request body: %v", err)
	}
	if sum := sha256.Sum256(body.Bytes()); hex.EncodeToString(sum[:]) != capture.Request.BodySHA256 {
		t.Fatalf("the captured request body does not hash to its body_sha256 %s", capture.Request.BodySHA256)
	}
	rig := newPolicyRig(t)
	rig.deps.legionKeyPolicy = legionKeyEnforce
	const shared = "reserved-key-replay-token"
	mux := policyMux(rig.routes, listenerAPIAuth{token: shared}, logging.NewWithWriter("test-machine", &logtest.Buffer{}))
	request := httptest.NewRequest(capture.Request.Method, capture.Request.Path, bytes.NewReader(body.Bytes()))
	for name, value := range capture.Request.Headers {
		request.Header.Set(name, value)
	}
	request.Header.Set("Authorization", "Bearer "+shared)
	request.Host = "127.0.0.1:9020"
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	if recorder.Code != capture.Response.Status || recorder.Body.String() != capture.Response.Body {
		t.Fatalf("the listener answers the captured request %d %q, want the capture's %d %q",
			recorder.Code, recorder.Body.String(), capture.Response.Status, capture.Response.Body)
	}
	if got, want := recorder.Header().Get("Content-Type"), capture.Response.Headers["Content-Type"]; got != want {
		t.Fatalf("the listener answers with Content-Type %q, want the capture's %q", got, want)
	}
}
