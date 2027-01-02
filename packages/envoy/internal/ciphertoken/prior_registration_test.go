package ciphertoken_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
)

const (
	movePriorPrincipal = "service:system:serviceaccount:example-legacy:example-session"
	movePriorKey       = "example-old-key"
	movePriorJSON      = `{"principal":"` + movePriorPrincipal + `","key_thumbprint":"` + movePriorKey + `"}`
	moveSession        = "01910000-0000-7000-8000-000000000008"
)

func TestSessionCallerCarriesPriorRegistrationOnlyForAnAttestedPersonPod(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, session, sandbox, prior string
		pod, want                     bool
	}{
		{name: "box", session: moveSession, sandbox: "other-sandbox", prior: movePriorJSON},
		{name: "unattested pod", session: moveSession, pod: true, prior: movePriorJSON},
		{name: "no recorded session", session: "unattested-name", sandbox: "box-uid", pod: true, prior: movePriorJSON},
		{name: "nonlegacy principal spelling", session: moveSession, sandbox: "box-uid", pod: true, prior: `{"principal":"person:ada@example.com","key_thumbprint":"key"}`},
		{name: "no old key", session: moveSession, sandbox: "box-uid", pod: true, prior: `{"principal":"` + movePriorPrincipal + `"}`},
		{name: "attested keyless pod", session: moveSession, sandbox: "box-uid", pod: true},
		{name: "attested keyed pod", session: moveSession, sandbox: "box-uid", pod: true, prior: movePriorJSON, want: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var answer ciphertoken.Introspection
			if err := json.Unmarshal([]byte(moveIntrospection(t, "new-key", row.session, row.sandbox, row.pod, row.prior)), &answer); err != nil {
				t.Fatal(err)
			}
			caller, err := ciphertoken.SessionCaller(answer)
			if err != nil {
				t.Fatal(err)
			}
			got := caller.PriorRegistration
			if !row.want {
				if got != nil {
					t.Errorf("caller carries prior registration without attestation: %v", got)
				}
				return
			}
			if got == nil || got.Principal != movePriorPrincipal || got.KeyThumbprint != movePriorKey {
				t.Fatal("attested caller did not carry the exact prior registration")
			}
		})
	}
}

func TestPriorRegistrationOnACachedCallerIsIndependent(t *testing.T) {
	t.Parallel()
	rig := newRig(t)
	signer := newSigner(t)
	const token = "move-session-broker-token"
	rig.broker.SaysRaw(token, moveIntrospection(t, signer.jkt, moveSession, "box-uid", true, movePriorJSON))
	first, err := rig.verifier.Verify(t.Context(), signer.at(resourcePath, token))
	if err != nil {
		t.Fatal(err)
	}
	if first.PriorRegistration == nil || first.PriorRegistration.KeyThumbprint != movePriorKey {
		t.Fatal("first verification did not carry the old key")
	}
	first.PriorRegistration.KeyThumbprint = "caller-local mutation"
	second, err := rig.verifier.Verify(t.Context(), signer.at(resourcePath, token))
	if err != nil {
		t.Fatal(err)
	}
	if second.PriorRegistration == nil || second.PriorRegistration.KeyThumbprint != movePriorKey || rig.broker.Count() != 1 {
		t.Fatalf("second verification did not read the original old key from one cached answer; introspections = %d", rig.broker.Count())
	}
}

func moveIntrospection(t *testing.T, key, session, sandbox string, pod bool, prior string) string {
	t.Helper()
	answer := map[string]any{
		"active": true, "client_id": ciphertoken.ExchangeClientID, "jkt": key,
		"session": session, "person": "ada@example.com", "person_pod": pod, "sandbox_uid": sandbox,
		"project_scope": "person", "exp": time.Now().Add(time.Minute).Unix(), "valid_for": 8,
	}
	if prior != "" {
		answer["prior_registration"] = json.RawMessage(prior)
	}
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}
