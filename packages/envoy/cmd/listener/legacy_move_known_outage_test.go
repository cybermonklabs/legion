package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/listenerwire"
)

// A pod whose token still states a legacy move registers through a known-session outage as a
// session that never moved does, once the session's entry is its own registration's: the move is
// done. While the move is open, with the source's entry standing or with no entry, the listener
// cannot judge the move and answers 503.
func TestAMovedPodRegistersThroughAKnownSessionOutageOnceItsMoveIsDone(t *testing.T) {
	const legacyAccount = "system:serviceaccount:agent-sessions:agent-session"
	for _, row := range []struct {
		name    string
		moved   bool
		noEntry bool
		status  int
	}{
		{"the move is done", true, false, http.StatusOK},
		{"control: the move is open and the source's entry stands", false, false, http.StatusServiceUnavailable},
		{"control: the move is open and the session has no entry", false, true, http.StatusServiceUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newRegistrationKeyRig(t)
			legacy := ciphertokentest.NewCaller(t)
			registerForContinuity(t, rig, continuityRegistration{rig.handler, legacy, "legacy-pod",
				serviceAnswer(registrationKeySession, legacyAccount, legacy.JKT()), ""}, http.StatusOK)
			pod := ciphertokentest.NewCaller(t)
			claims := sessionAnswer(registrationKeySession, "sami@theorem.dev", pod.JKT())
			claims.PersonPod, claims.SandboxUID = true, "019a0000-1234-7000-8000-000000000009"
			prior, err := json.Marshal(map[string]any{"prior_registration": map[string]string{
				"principal": "service:" + legacyAccount, "key_thumbprint": legacy.JKT(),
			}})
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(prior, &claims); err != nil {
				t.Fatal(err)
			}
			if row.moved {
				registerForContinuity(t, rig, continuityRegistration{rig.handler, pod, "moved-pod", claims, ""}, http.StatusOK)
				record, found, err := rig.deps.known.Read(t.Context(), registrationKeySession)
				if err != nil || !found || record.Principal != "person:sami@theorem.dev" || record.PendingMove != nil {
					t.Fatalf("control: the move left the record %+v (found %t, err %v); want it to name the moved principal", record, found, err)
				}
			}
			js := rig.deps.client.JS()
			if row.noEntry {
				entries, err := js.KeyValue(bus.SessionBucket)
				if err != nil {
					t.Fatal(err)
				}
				if err := entries.Delete(registrationKeySession); err != nil {
					t.Fatal(err)
				}
			}
			if err := js.DeleteKeyValue(bus.KnownSessionBucket); err != nil {
				t.Fatalf("delete the known-session bucket: %v", err)
			}
			rig.broker.Says("moved-pod", claims)
			data, err := json.Marshal(map[string]any{
				"session_id": registrationKeySession, "topics": []string{registrationKeyTopic}, "title": "moved-pod",
				"delivery": map[string]any{"consumer": true, "epoch": "continuity"},
			})
			if err != nil {
				t.Fatal(err)
			}
			answer := httptest.NewRecorder()
			rig.handler.ServeHTTP(answer, brokerTokenRequest(t, pod, http.MethodPost, "/v1/interests/subscribe", "moved-pod", string(data)))
			requireStatus(t, answer, row.status, row.name)
			if row.status == http.StatusServiceUnavailable && !strings.Contains(answer.Body.String(), listenerwire.CodeKnownRecordUnreadable) {
				t.Fatalf("%s: answered 503 for another reason: %s", row.name, strings.TrimSpace(answer.Body.String()))
			}
		})
	}
}
