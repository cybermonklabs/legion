package main

import (
	"crypto/ecdsa"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func delegationListener(t *testing.T, broker *ciphertest.Rig, key *ecdsa.PrivateKey) (*brokerRig, *brokerTokens) {
	t.Helper()
	rig := newBrokerRig(t)
	rig.deps.confirmed = newConfirmedRecord(t)
	accountFile := filepath.Join(t.TempDir(), "listener-account-token")
	if err := os.WriteFile(accountFile, []byte(broker.ListenerToken), 0o600); err != nil {
		t.Fatalf("write the listener's introspection identity: %v", err)
	}
	tokens := newBrokerTokens(listenerBrokerConfig{
		BrokerURL:        broker.URL,
		AccountTokenFile: accountFile,
		Origin:           listenerBrokerOrigin,
	})
	if err := tokens.open(testwait.Context(t), rig.deps.client.Conn, 1, withSpentProofRequestWait(untilGiveUp(t))); err != nil {
		t.Fatalf("open the real broker's listener credential: %v", err)
	}
	rig.caller = ciphertokentest.NewCallerWith(t, key)
	rig.handler = apiAuth(listenerAPIAuth{brokers: tokens, logger: logging.NewWithWriter("test-machine", rig.logs)}, rig.routes)
	return rig, tokens
}

func delegationListenerReceiver(t *testing.T, rig *brokerRig, sessionID string) *sessionStandIn {
	t.Helper()
	config := *rig.deps.delivery
	config.machineID = "test-machine"
	relays, err := startSessionRelays(rig.deps.consumers, config)
	if err != nil {
		t.Fatalf("start the listener's session relays: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "the delegation listener's session relays to stop", func() {
			relays.stop(testwait.Context(t))
		})
	})
	// The test judges delivery and authorization, not receipt timeouts or relay backoff.
	relays.clock = clocktest.New(time.Now())
	relays.setOwned(endlessTerm())
	standIn := startSessionStandIn(t, testnats.URL(t), sessionID, answerDone)
	answer := rig.call(t, rig.open, http.MethodPost, "", "/v1/interests/subscribe", consumerRegistration(sessionID, "delegation-receiver"))
	var registration subscribeAnswer
	if err := json.Unmarshal(answer.Body.Bytes(), &registration); err != nil || answer.Code != http.StatusOK || registration.Delivery == nil || registration.Delivery.Mode != "consumer" {
		t.Fatalf("register the direct-send recipient: %d %s (%v), want 200 with consumer delivery", answer.Code, answer.Body.String(), err)
	}
	return standIn
}

func delegationListenerState(t *testing.T, rig *brokerRig) map[string]uint64 {
	t.Helper()
	state := (&bodyLimitRig{client: rig.deps.client}).storedState(t)
	// Authenticating a refused request spends its proof, but must change no application state.
	delete(state, "KV_"+bus.DPoPProofBucket)
	return state
}

func delegationListenerRefused(t *testing.T, rig *brokerRig, token, method, path, body string, upgrade bool) {
	t.Helper()
	before := delegationListenerState(t, rig)
	request := brokerTokenRequest(t, rig.caller, method, path, token, body).WithContext(testwait.Context(t))
	if upgrade {
		request.Header.Set("Connection", "Upgrade")
		request.Header.Set("Upgrade", "websocket")
		request.Header.Set("Sec-WebSocket-Version", "13")
		request.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	}
	answer := httptest.NewRecorder()
	rig.handler.ServeHTTP(answer, request)
	var refusal struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil || answer.Code != http.StatusForbidden || !strings.Contains(strings.ToLower(refusal.Error), "delegat") {
		t.Errorf("%s %s: %d %s (%v), want 403 naming delegation narrowing", method, path, answer.Code, answer.Body.String(), err)
	}
	if after := delegationListenerState(t, rig); !maps.Equal(before, after) {
		t.Errorf("%s %s changed application state despite delegation refusal: before %v, after %v", method, path, before, after)
	}
}

func delegationListenerSentOnce(t *testing.T, rig *brokerRig, receiver *sessionStandIn, token, target, source, body string) {
	t.Helper()
	var request struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		t.Fatalf("decode the direct-send request: %v", err)
	}
	subject := contracts.LegacyAgentSubject(target)
	before, err := readStored(testwait.Context(t), rig.deps.client, subject)
	if err != nil {
		t.Fatalf("read the recipient's messages before the send: %v", err)
	}
	answer := rig.send(t, token, "/v1/messages/send", body)
	var sent struct {
		contracts.Envelope
		Recipient string `json:"recipient"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &sent); err != nil || answer.Code != http.StatusOK {
		t.Fatalf("direct send as %q: %d %s (%v), want 200", source, answer.Code, answer.Body.String(), err)
	}
	if sent.Recipient != target || sent.SourceSession != source || sent.Topic != subject || sent.Role != "" || sent.EventID == "" || sent.PayloadSummary != request.Message {
		t.Fatalf("direct-send answer lost its source or session target: %+v", sent)
	}
	frame := receiver.receive(t, 1)[0]
	if frame.item.EventID != sent.EventID || frame.item.SourceSession != source || frame.item.Role != "" || frame.item.PayloadSummary != request.Message {
		t.Fatalf("the recipient got %+v, want the direct-send envelope %+v", frame.item, sent.Envelope)
	}
	awaitAcked(t, rig.deps.consumers.consumers, target, frame.seq)
	after, err := readStored(testwait.Context(t), rig.deps.client, subject)
	if err != nil {
		t.Fatalf("read the recipient's messages after the send: %v", err)
	}
	if len(after) != len(before)+1 {
		t.Fatalf("the direct send stored %d messages, want one", len(after)-len(before))
	}
	receiver.noneThroughPublishedMarker(t, rig.deps.client, subject, "after the one direct send")
}

func delegationListenerWalk(t *testing.T, rig *brokerRig, receiver *sessionStandIn, token, subject, target string, wantUnauthorized bool) {
	t.Helper()
	patterns := map[string]bool{}
	walked := 0
	for _, route := range v1Walk {
		t.Run(route.method+" "+route.pattern, func(t *testing.T) {
			path := strings.ReplaceAll(route.path, walkSession, subject)
			body := strings.ReplaceAll(route.body, walkSession, subject)
			if _, pattern := rig.routes.Handler(httptest.NewRequest(route.method, path, nil)); pattern != route.pattern {
				t.Fatalf("%s %s resolves to %q, want mounted pattern %q", route.method, path, pattern, route.pattern)
			}
			if wantUnauthorized {
				before := delegationListenerState(t, rig)
				answer := rig.call(t, rig.handler, route.method, token, path, body)
				if answer.Code != http.StatusUnauthorized {
					t.Errorf("%s %s: %d %s, want 401 from the default verifier", route.method, path, answer.Code, answer.Body.String())
				}
				if after := delegationListenerState(t, rig); !maps.Equal(before, after) {
					t.Errorf("%s %s changed application state: before %v, after %v", route.method, path, before, after)
				}
			} else if route.method == http.MethodPost && path == "/v1/messages/send" {
				body = marshalled(t, map[string]any{
					"target_session": target, "source_session": subject, "message": "a direct delegated reply",
				})
				delegationListenerSentOnce(t, rig, receiver, token, target, subject, body)
			} else {
				delegationListenerRefused(t, rig, token, route.method, path, body, path == "/v1/sessions/"+subject+"/relay")
			}
			walked++
			patterns[route.pattern] = true
		})
	}
	if walked != len(v1Walk) || len(patterns) != v1RoutePatterns {
		t.Fatalf("walked %d of %d requests over %d of %d mounted patterns", walked, len(v1Walk), len(patterns), v1RoutePatterns)
	}
}
