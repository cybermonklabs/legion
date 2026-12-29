package oauthstore_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

func TestTheRefusalNamesTheKindOfItsHolderAndNoIdentity(t *testing.T) {
	for _, c := range []struct {
		holder, claimant, want string
		fixed, registered      bool
	}{
		{holder: personPrincipal, claimant: gracePrincipal, want: "another person"},
		{holder: graceSignIn, claimant: personPrincipal, want: "another person's Dispatch sign-in"},
		{holder: adaOtherSignIn, claimant: adaSignIn, want: "another Dispatch sign-in of the same person"},
		{holder: machineHolder, claimant: personPrincipal, want: "a machine's own Google identity"},
		{holder: accountPrincipal, claimant: personPrincipal, want: "a Kubernetes service account's pods"},
		{holder: workflowPrincipal, claimant: personPrincipal, want: "a GitHub Actions workflow"},
		{holder: "named:ACME:ada@example.com", claimant: personPrincipal, want: "another identity"},
		{holder: accountPrincipal, claimant: personPrincipal, fixed: true, want: "the identity the broker's configuration fixes it for"},
		{holder: accountPrincipal, claimant: personPrincipal, fixed: true, registered: true,
			want: "the identity a live actor binding registered it for"},
		{holder: "", claimant: personPrincipal, fixed: true, registered: true,
			want: "the identity that registered the name, which the registration that holds it did not record"},
	} {
		held := &oauthstore.SessionHeldError{Session: "s", Holder: c.holder, Fixed: c.fixed, Registered: c.registered}
		if got := held.HolderKind(c.claimant); got != c.want {
			t.Errorf("HolderKind of %q for %q = %q, want %q", c.holder, c.claimant, got, c.want)
		}
	}
}

func TestDeclaresHandoverNamesAPersonHandoverAlone(t *testing.T) {
	s, _ := newStore(t)
	const session = "01a294ea-93f5-736f-bfff-c003ea7fcb8f"
	s.SetSessionHandovers([]oauthstore.SessionHandover{
		{Session: session, From: machineHolder, To: personPrincipal},
		{Session: "pod-session", From: personPrincipal, To: accountPrincipal, Registrar: "system:serviceaccount:example-ns:example-daemon"},
	})
	for _, c := range []struct {
		session, from, to string
		want              bool
	}{
		{session, machineHolder, personPrincipal, true},
		{session, accountPrincipal, personPrincipal, false},
		{session, machineHolder, gracePrincipal, false},
		{"pod-session", personPrincipal, accountPrincipal, false},
		{"another-session", machineHolder, personPrincipal, false},
	} {
		if got := s.DeclaresHandover(c.session, c.from, c.to); got != c.want {
			t.Errorf("DeclaresHandover(%s, %q, %q) = %t, want %t", c.session, c.from, c.to, got, c.want)
		}
	}
}
