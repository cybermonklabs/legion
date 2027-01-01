package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

// A pod whose token still states a legacy move registers through a known-session outage as a
// session that never moved does, once the session's entry names it. While the session's entry
// names the source, or the session has no entry, the listener cannot judge the move and answers 503.
func TestAMovedPodRegistersThroughAKnownSessionOutageOnceItsMoveIsDone(t *testing.T) {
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
				serviceAnswer(registrationKeySession, legacyMoveAccount, legacy.JKT()), ""}, http.StatusOK)
			pod := ciphertokentest.NewCaller(t)
			claims := legacyMoveClaims(t, pod, legacy)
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
			answer := subscribeWithToken(t, rig, pod, "moved-pod", claims)
			requireStatus(t, answer, row.status, row.name)
			body := answer.Body.String()
			if row.status == http.StatusServiceUnavailable &&
				(!strings.Contains(body, listenerwire.CodeKnownRecordUnreadable) || !strings.Contains(body, session.ErrKnownSessionsUnavailable.Error())) {
				t.Fatalf("%s: answered 503 for another reason than the store outage: %s", row.name, strings.TrimSpace(body))
			}
		})
	}
}
