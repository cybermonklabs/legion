package main

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
)

// A legacy agent-sessions pod registers as the shared legacy account's service principal. A
// person's Engineering pod that resumes the same session id with no move's prior registration is
// refused, attested or not, until an operator deletes the known-session record and the session's entry.
func TestALegacyPodsRecordRefusesAPersonsPodUntilAnOperatorDeletesIt(t *testing.T) {
	const legacyAccount = "system:serviceaccount:agent-sessions:agent-session"
	rig := newRegistrationKeyRig(t)
	legacy := ciphertokentest.NewCaller(t)
	registerForContinuity(t, rig, continuityRegistration{rig.handler, legacy, "legacy-pod",
		serviceAnswer(registrationKeySession, legacyAccount, legacy.JKT()), ""}, http.StatusOK)
	record, found, err := rig.deps.known.Read(t.Context(), registrationKeySession)
	if err != nil || !found || record.Principal != "service:"+legacyAccount || record.KeyThumbprint != legacy.JKT() {
		t.Fatalf("the legacy registration recorded principal %q and key %q; want %q holding %q",
			record.Principal, record.KeyThumbprint, "service:"+legacyAccount, legacy.JKT())
	}
	pod := ciphertokentest.NewCaller(t)
	for _, attested := range []bool{true, false} {
		claims := sessionAnswer(registrationKeySession, "sami@theorem.dev", pod.JKT())
		claims.PersonPod = true
		if attested {
			claims.SandboxUID = "019a0000-1234-7000-8000-000000000009"
		}
		registerForContinuity(t, rig, continuityRegistration{rig.handler, pod, "engineering-pod", claims, ""}, http.StatusForbidden)
	}
	kv, err := rig.deps.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	if err := kv.Delete(registrationKeySession); err != nil {
		t.Fatalf("the operator's delete could not clear the record: %v", err)
	}
	claims := sessionAnswer(registrationKeySession, "sami@theorem.dev", pod.JKT())
	claims.PersonPod, claims.SandboxUID = true, "019a0000-1234-7000-8000-000000000009"
	registerForContinuity(t, rig, continuityRegistration{rig.handler, pod, "engineering-pod", claims, ""}, http.StatusServiceUnavailable)
	entries, err := rig.deps.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the bucket of the entries: %v", err)
	}
	if err := entries.Delete(registrationKeySession); err != nil {
		t.Fatalf("the operator's delete could not clear the session's entry: %v", err)
	}
	proof := registerForContinuity(t, rig, continuityRegistration{rig.handler, pod, "engineering-pod", claims, ""}, http.StatusOK)
	if proof == "" {
		t.Fatal("after the delete the person's pod got no registration proof")
	}
	landed, found, err := rig.deps.known.Read(t.Context(), registrationKeySession)
	if err != nil || !found || landed.Principal != "person:sami@theorem.dev" || landed.KeyThumbprint != pod.JKT() {
		t.Fatalf("after the delete the record holds principal %q and key %q", landed.Principal, landed.KeyThumbprint)
	}
}
