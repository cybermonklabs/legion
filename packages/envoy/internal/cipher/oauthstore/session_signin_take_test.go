package oauthstore_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
)

const (
	adaSignIn      = "consented:ada@example.com:4f1c2b9e-0000-4000-8000-000000000001"
	adaOtherSignIn = "consented:ada@example.com:4f1c2b9e-0000-4000-8000-000000000002"
	graceSignIn    = "consented:grace@example.com:4f1c2b9e-0000-4000-8000-000000000003"
	gracePrincipal = "person:grace@example.com"
	machineHolder  = "google:fleet@example-project.iam.gserviceaccount.com"
)

func TestAPersonTakesANameFromTheirOwnDispatchSignInAlone(t *testing.T) {
	ctx := context.Background()
	hour := time.Now().Add(time.Hour)
	for _, c := range []struct {
		name      string
		holder    string
		claimant  string
		fixed     bool
		reserved  bool
		wantTaken string
		want      error
	}{
		{name: "the person takes it from their own sign-in", holder: adaSignIn, claimant: personPrincipal, wantTaken: adaSignIn},
		{name: "the person's login is folded before it is compared", holder: "consented:Ada@Example.com:4f1c2b9e-0000-4000-8000-000000000001", claimant: personPrincipal, wantTaken: "consented:Ada@Example.com:4f1c2b9e-0000-4000-8000-000000000001"},
		{name: "another person is refused", holder: graceSignIn, claimant: personPrincipal, want: oauthstore.ErrSessionHeld},
		{name: "another sign-in of the same person is refused", holder: adaSignIn, claimant: adaOtherSignIn, want: oauthstore.ErrSessionHeld},
		{name: "a sign-in never takes from its person", holder: personPrincipal, claimant: adaSignIn, want: oauthstore.ErrSessionHeld},
		{name: "a machine's own identity is refused to the person", holder: machineHolder, claimant: personPrincipal, want: oauthstore.ErrSessionHeld},
		{name: "a pod's account is refused to the person", holder: accountPrincipal, claimant: personPrincipal, want: oauthstore.ErrSessionHeld},
		{name: "a name the configuration fixes for the sign-in stays its", holder: adaSignIn, claimant: personPrincipal, fixed: true, want: oauthstore.ErrSessionHeld},
		{name: "a reserved name stays refused", holder: adaSignIn, claimant: personPrincipal, reserved: true, want: oauthstore.ErrSessionHeld},
		{name: "another person's own principal is refused a sign-in's name", holder: adaSignIn, claimant: gracePrincipal, want: oauthstore.ErrSessionHeld},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, pool := newStore(t)
			const session = "01a294ea-93f5-736f-bfff-c003ea7fcb8f"
			if _, err := s.BindSession(ctx, session, c.holder, c.fixed, hour); err != nil {
				t.Fatalf("the holder %q claims %s: %v", c.holder, session, err)
			}
			if c.reserved {
				s.Reserved = map[string]string{session: daemonPrincipal}
			}
			taken, err := s.BindSession(ctx, session, c.claimant, false, hour)
			if !errors.Is(err, c.want) || taken != c.wantTaken {
				t.Fatalf("BindSession(%s, %q) over %q = %q, %v, want %q, %v", session, c.claimant, c.holder, taken, err, c.wantTaken, c.want)
			}
			want := c.holder
			if c.want == nil {
				want = c.claimant
			}
			if got, _, _ := heldBy(t, pool, session); got != want {
				t.Fatalf("%s is held by %q, want %q", session, got, want)
			}
		})
	}
}

func TestAPersonHandoverHandsTheNameToThatPersonFromThatHolderAlone(t *testing.T) {
	ctx := context.Background()
	hour := time.Now().Add(time.Hour)
	const session = "01a294ea-93f5-736f-bfff-c003ea7fcb8f"
	declared := oauthstore.SessionHandover{Session: session, From: machineHolder, To: personPrincipal}
	for _, c := range []struct {
		name, holder, claimant string
		registrar, actor       string
		fixed, reserved        bool
		wantTaken              string
		want                   error
	}{
		{name: "the person takes it from the declared holder", holder: machineHolder, claimant: personPrincipal, wantTaken: machineHolder},
		{name: "the person's pod trade takes it too", holder: machineHolder, claimant: personPrincipal, registrar: "system:serviceaccount:example-ns:example-daemon", wantTaken: machineHolder},
		{name: "the person's trade through the declared holder as its machine takes it", holder: machineHolder, claimant: personPrincipal, actor: machineHolder, wantTaken: machineHolder},
		{name: "the person's trade through a machine holding it with no matching entry is admitted, and the machine keeps it", holder: otherMachinePrincipal, claimant: personPrincipal, actor: otherMachinePrincipal},
		{name: "a fixed name stays its holder's through that holder as the machine", holder: machineHolder, claimant: personPrincipal, actor: machineHolder, fixed: true, want: oauthstore.ErrSessionHeld},
		{name: "a reserved name stays refused through its holder as the machine", holder: machineHolder, claimant: personPrincipal, actor: machineHolder, reserved: true, want: oauthstore.ErrSessionHeld},
		{name: "another person is refused", holder: machineHolder, claimant: gracePrincipal, want: oauthstore.ErrSessionHeld},
		{name: "a pod's account is refused", holder: machineHolder, claimant: accountPrincipal, want: oauthstore.ErrSessionHeld},
		{name: "a holder other than the declared one keeps it", holder: accountPrincipal, claimant: personPrincipal, want: oauthstore.ErrSessionHeld},
		{name: "a name the configuration fixes stays its", holder: machineHolder, claimant: personPrincipal, fixed: true, want: oauthstore.ErrSessionHeld},
		{name: "a reserved name stays refused", holder: machineHolder, claimant: personPrincipal, reserved: true, want: oauthstore.ErrSessionHeld},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, pool := newStore(t)
			s.SetSessionHandovers([]oauthstore.SessionHandover{declared})
			if _, err := s.BindSession(ctx, session, c.holder, c.fixed, hour); err != nil {
				t.Fatalf("the holder %q claims %s: %v", c.holder, session, err)
			}
			if c.reserved {
				s.Reserved = map[string]string{session: daemonPrincipal}
			}
			take, err := s.BindExchangeSession(ctx, oauthstore.ExchangeClaim{Session: session, Principal: c.claimant, Expires: hour, Registrar: c.registrar, Actor: c.actor})
			if !errors.Is(err, c.want) || take.From != c.wantTaken || take.HandedOver != (c.wantTaken != "") {
				t.Fatalf("claim of %s by %q over %q = %+v, %v, want it taken from %q, handed over %t, %v", session, c.claimant, c.holder, take, err, c.wantTaken, c.wantTaken != "", c.want)
			}
			var held *oauthstore.SessionHeldError
			if c.holder == accountPrincipal && (!errors.As(err, &held) || held.DeclaredFrom != machineHolder) {
				t.Fatalf("the refusal over an undeclared holder = %v, want it to carry the declared from %q for the operator's line", err, machineHolder)
			}
			want := c.holder
			if c.want == nil && c.wantTaken != "" {
				want = c.claimant
			}
			if got, _, _ := heldBy(t, pool, session); got != want {
				t.Fatalf("%s is held by %q, want %q", session, got, want)
			}
		})
	}
}
