package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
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

// Through a known-session outage, a registration that states a move passes only where the session's
// entry names its key. Another Sandbox of the same person, the moved pod under a new key, and a key
// beside an entry that names no principal, with another key or none, get 503 until the listener can
// read the move again.
func TestThroughAKnownSessionOutageAMoveRegistersOnlyWithTheEntrysKey(t *testing.T) {
	for _, row := range []struct {
		name   string
		caller func(t *testing.T, rig *brokerRig, pod, legacy *ciphertokentest.Caller) (*ciphertokentest.Caller, ciphertoken.Introspection)
		status int
	}{
		{"another Sandbox of the same person", func(t *testing.T, _ *brokerRig, _, legacy *ciphertokentest.Caller) (*ciphertokentest.Caller, ciphertoken.Introspection) {
			other := ciphertokentest.NewCaller(t)
			claims := legacyMoveClaims(t, other, legacy)
			claims.SandboxUID = "019a0000-1234-7000-8000-00000000000a"
			return other, claims
		}, http.StatusServiceUnavailable},
		{"the moved pod under a new key", func(t *testing.T, _ *brokerRig, _, legacy *ciphertokentest.Caller) (*ciphertokentest.Caller, ciphertoken.Introspection) {
			restarted := ciphertokentest.NewCaller(t)
			return restarted, legacyMoveClaims(t, restarted, legacy)
		}, http.StatusServiceUnavailable},
		{"an entry that names no principal and another key", func(t *testing.T, rig *brokerRig, pod, legacy *ciphertokentest.Caller) (*ciphertokentest.Caller, ciphertoken.Introspection) {
			admitEntryAs(t, rig, session.NewAdmissionToken("", ciphertokentest.NewCaller(t).JKT()))
			return pod, legacyMoveClaims(t, pod, legacy)
		}, http.StatusServiceUnavailable},
		{"an entry that names neither a principal nor a key", func(t *testing.T, rig *brokerRig, pod, legacy *ciphertokentest.Caller) (*ciphertokentest.Caller, ciphertoken.Introspection) {
			admitEntryAs(t, rig, session.NewAdmissionToken("", ""))
			return pod, legacyMoveClaims(t, pod, legacy)
		}, http.StatusServiceUnavailable},
		{"control: the moved pod under its own key", func(t *testing.T, _ *brokerRig, pod, legacy *ciphertokentest.Caller) (*ciphertokentest.Caller, ciphertoken.Introspection) {
			return pod, legacyMoveClaims(t, pod, legacy)
		}, http.StatusOK},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newRegistrationKeyRig(t)
			legacy := ciphertokentest.NewCaller(t)
			registerForContinuity(t, rig, continuityRegistration{rig.handler, legacy, "legacy-pod",
				serviceAnswer(registrationKeySession, legacyMoveAccount, legacy.JKT()), ""}, http.StatusOK)
			pod := ciphertokentest.NewCaller(t)
			registerForContinuity(t, rig, continuityRegistration{rig.handler, pod, "moved-pod", legacyMoveClaims(t, pod, legacy), ""}, http.StatusOK)
			caller, claims := row.caller(t, rig, pod, legacy)
			if err := rig.deps.client.JS().DeleteKeyValue(bus.KnownSessionBucket); err != nil {
				t.Fatalf("delete the known-session bucket: %v", err)
			}
			answer := subscribeWithToken(t, rig, caller, "next-pod", claims)
			requireStatus(t, answer, row.status, row.name)
			body := answer.Body.String()
			if row.status == http.StatusServiceUnavailable &&
				(!strings.Contains(body, listenerwire.CodeKnownRecordUnreadable) || !strings.Contains(body, session.ErrKnownSessionsUnavailable.Error())) {
				t.Fatalf("%s: answered 503 for another reason than the store outage: %s", row.name, strings.TrimSpace(body))
			}
			if got := answer.Header().Get("Retry-After"); row.status == http.StatusServiceUnavailable && got == "" {
				t.Fatalf("%s: answered 503 with no Retry-After", row.name)
			}
		})
	}
}

func admitEntryAs(t *testing.T, rig *brokerRig, admissionToken string) {
	t.Helper()
	entry, found, err := rig.deps.sessions.ReadEntry(t.Context(), registrationKeySession)
	if err != nil || !found {
		t.Fatalf("read the session's entry: found %t, err %v", found, err)
	}
	entry.AdmissionToken = admissionToken
	if err := rig.deps.sessions.Put(registrationKeySession, entry); err != nil {
		t.Fatal(err)
	}
}
