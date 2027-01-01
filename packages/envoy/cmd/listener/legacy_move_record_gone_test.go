package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
)

const legacyMoveAccount = "system:serviceaccount:agent-sessions:agent-session"

// A move whose session has no known-session record is judged by the session's entry, as a session
// that never moved is: with the source's entry standing it is answered 503 and the source registers
// again, and with no entry it registers, and the source cannot register again.
func TestAMoveWithNoKnownRecordIsJudgedByTheSessionsEntry(t *testing.T) {
	for _, row := range []struct {
		name       string
		noEntry    bool
		status     int
		refusal    string
		sourceThen int
	}{
		{"the source's entry stands", false, http.StatusServiceUnavailable, "no known-session record that says who may change this session", http.StatusOK},
		{"the session has no entry", true, http.StatusOK, "", http.StatusForbidden},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newRegistrationKeyRig(t)
			legacy := ciphertokentest.NewCaller(t)
			registerForContinuity(t, rig, continuityRegistration{rig.handler, legacy, "legacy-pod",
				serviceAnswer(registrationKeySession, legacyMoveAccount, legacy.JKT()), ""}, http.StatusOK)
			pod := ciphertokentest.NewCaller(t)
			claims := legacyMoveClaims(t, pod, legacy)
			js := rig.deps.client.JS()
			known, err := js.KeyValue(bus.KnownSessionBucket)
			if err != nil {
				t.Fatal(err)
			}
			if err := known.Delete(registrationKeySession); err != nil {
				t.Fatal(err)
			}
			if row.noEntry {
				entries, err := js.KeyValue(bus.SessionBucket)
				if err != nil {
					t.Fatal(err)
				}
				if err := entries.Delete(registrationKeySession); err != nil {
					t.Fatal(err)
				}
			}
			answer := subscribeWithToken(t, rig, pod, "moved-pod", claims)
			requireStatus(t, answer, row.status, row.name)
			if row.refusal != "" && !strings.Contains(answer.Body.String(), row.refusal) {
				t.Fatalf("%s: answered for another reason: %s", row.name, strings.TrimSpace(answer.Body.String()))
			}
			if row.status == http.StatusOK {
				record, found, err := rig.deps.known.Read(t.Context(), registrationKeySession)
				if err != nil || !found || record.Principal != "person:sami@theorem.dev" || record.KeyThumbprint != pod.JKT() || record.PendingMove != nil {
					t.Fatalf("the move left the record %+v (found %t, err %v); want the moved principal and key with no pending move", record, found, err)
				}
			}
			source := subscribeWithToken(t, rig, legacy, "legacy-pod", serviceAnswer(registrationKeySession, legacyMoveAccount, legacy.JKT()))
			requireStatus(t, source, row.sourceThen, "the source registers again")
		})
	}
}

func legacyMoveClaims(t *testing.T, pod, legacy *ciphertokentest.Caller) ciphertoken.Introspection {
	t.Helper()
	claims := sessionAnswer(registrationKeySession, "sami@theorem.dev", pod.JKT())
	claims.PersonPod, claims.SandboxUID = true, "019a0000-1234-7000-8000-000000000009"
	prior, err := json.Marshal(map[string]any{"prior_registration": map[string]string{
		"principal": "service:" + legacyMoveAccount, "key_thumbprint": legacy.JKT(),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(prior, &claims); err != nil {
		t.Fatal(err)
	}
	return claims
}

func subscribeWithToken(t *testing.T, rig *brokerRig, caller *ciphertokentest.Caller, token string, claims ciphertoken.Introspection) *httptest.ResponseRecorder {
	t.Helper()
	rig.broker.Says(token, claims)
	data, err := json.Marshal(map[string]any{
		"session_id": registrationKeySession, "topics": []string{registrationKeyTopic}, "title": token,
		"delivery": map[string]any{"consumer": true, "epoch": "continuity"},
	})
	if err != nil {
		t.Fatal(err)
	}
	answer := httptest.NewRecorder()
	rig.handler.ServeHTTP(answer, brokerTokenRequest(t, caller, http.MethodPost, "/v1/interests/subscribe", token, string(data)))
	return answer
}
