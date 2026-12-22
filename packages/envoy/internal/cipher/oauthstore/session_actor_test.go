package oauthstore_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

// The principals the acting machine's tests claim names for, spelled as google.Principal and
// exchange.PersonPrincipal spell them: the machine a person signs in on, a machine of another
// account, and a second person of the deployment beside personPrincipal.
const (
	boxMachinePrincipal   = "google:example-box@example-project.iam.gserviceaccount.com"
	otherMachinePrincipal = "google:example-other@example-project.iam.gserviceaccount.com"
	strangerPrincipal     = "person:mallory@example.com"
)

// refusedNaming fails t unless err is the refusal of session naming holder, and fixed where the
// configuration holds the name.
func refusedNaming(t *testing.T, err error, session, holder string, fixed bool) {
	t.Helper()
	var refused *oauthstore.SessionHeldError
	if !errors.As(err, &refused) || !errors.Is(err, oauthstore.ErrSessionHeld) {
		t.Fatalf("the claim of %s answered %v, want a SessionHeldError that is ErrSessionHeld", session, err)
	}
	if want := (oauthstore.SessionHeldError{Session: session, Holder: holder, Fixed: fixed}); *refused != want {
		t.Errorf("the refusal of %s reads %+v, want %+v: it names the holder its lock read", session, *refused, want)
	}
}

// TestACloneKeepsTheActingMachine: the library clones a request's session before it stores and
// answers it, so a clone carries the acting machine's principal beside the principal itself, or
// the claim made from it would be the ordinary one, and the deadline its admission holds every
// token to, or a token minted from the clone would outlive it.
func TestACloneKeepsTheActingMachine(t *testing.T) {
	t.Parallel()
	until := time.Now().Add(time.Minute).UTC()
	session := oauthstore.NewExchangeSession()
	session.Principal, session.ActorPrincipal, session.AdmittedUntil = personPrincipal, boxMachinePrincipal, until
	clone, ok := session.Clone().(*oauthstore.ExchangeSession)
	if !ok || clone.Principal != personPrincipal || clone.ActorPrincipal != boxMachinePrincipal || !clone.AdmittedUntil.Equal(until) {
		t.Fatalf("Clone = %#v, want the principal %q, the acting machine %q and its deadline %s kept", session.Clone(), personPrincipal, boxMachinePrincipal, until)
	}
}

// TestAnAdmittedSessionsTokenEndsByItsDeadline: an access token's expiry asked past AdmittedUntil
// is held to it, one asked before it stands, and a refresh token's or a session without the
// deadline is untouched.
func TestAnAdmittedSessionsTokenEndsByItsDeadline(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	until := now.Add(2 * time.Minute)
	for _, c := range []struct {
		name  string
		until time.Time
		key   oauth2.TokenType
		asked time.Time
		want  time.Time
	}{
		{"an access token asked past the deadline", until, oauth2.AccessToken, now.Add(15 * time.Minute), until},
		{"an access token asked before it", until, oauth2.AccessToken, now.Add(time.Minute), now.Add(time.Minute)},
		{"a refresh token", until, oauth2.RefreshToken, now.Add(15 * time.Minute), now.Add(15 * time.Minute)},
		{"a session no admission holds", time.Time{}, oauth2.AccessToken, now.Add(15 * time.Minute), now.Add(15 * time.Minute)},
	} {
		t.Run(c.name, func(t *testing.T) {
			session := oauthstore.NewExchangeSession()
			session.AdmittedUntil = c.until
			session.SetExpiresAt(c.key, c.asked)
			if got := session.GetExpiresAt(c.key); !got.Equal(c.want) {
				t.Errorf("the expiry = %s, want %s", got, c.want)
			}
		})
	}
}

// TestAPersonOnTheMachineIsAdmittedUnderItsNameAndTheMachineKeepsIt: a session that traded as its
// machine before its person signed in on that machine keeps writing under its name once it trades
// as the person. The person's claim, carrying the machine as its actor, is admitted under the live
// name the machine holds, takes nothing and leaves the machine holding it, its hold carried to
// SessionRetention past the person's token so the name outlives what was minted under it. Every
// person signed in on a machine of that account is admitted the same way, so none of them can
// exclude another or the machine, and the machine's own claim of its name goes on passing.
func TestAPersonOnTheMachineIsAdmittedUnderItsNameAndTheMachineKeepsIt(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	const session = "resumed-session"
	soon := time.Now().Add(time.Minute)
	if _, err := s.BindSession(ctx, session, boxMachinePrincipal, false, soon); err != nil {
		t.Fatalf("the machine's own claim: %v", err)
	}
	later := time.Now().Add(2 * time.Hour)
	want := later.Add(oauthstore.SessionRetention).UTC()
	for _, c := range []struct {
		name, principal string
	}{
		{name: "the person signed in on the machine", principal: personPrincipal},
		{name: "another person signed in on a machine of the same account", principal: strangerPrincipal},
	} {
		take, err := s.BindExchangeSession(ctx, oauthstore.ExchangeClaim{Session: session, Principal: c.principal, Expires: later, Actor: boxMachinePrincipal})
		if err != nil || take != (oauthstore.SessionTake{}) {
			t.Fatalf("%s: the claim = %+v, %v, want it admitted, taking nothing", c.name, take, err)
		}
		if holder, expires, _ := heldBy(t, pool, session); holder != boxMachinePrincipal || expires.Sub(want).Abs() > time.Second {
			t.Fatalf("%s: %s is held by %q until %s, want the machine still, %q, until %s", c.name, session, holder, expires, boxMachinePrincipal, want)
		}
	}
	if taken, err := s.BindSession(ctx, session, boxMachinePrincipal, false, soon); err != nil || taken != "" {
		t.Fatalf("the machine's own claim after the people's = %q, %v, want its own name re-claimed", taken, err)
	}
	if holder, expires, _ := heldBy(t, pool, session); holder != boxMachinePrincipal || expires.Sub(want).Abs() > time.Second {
		t.Errorf("%s is held by %q until %s, want %q until %s: a re-claim never shortens the hold", session, holder, expires, boxMachinePrincipal, want)
	}
}

// TestAnActingMachineAdmitsOnlyUnderItsOwnLiveName: the acting machine admits a person under one
// kind of name alone, a live name that machine holds as an ordinary claim. A person signed in on
// the machine is refused a name another machine's account holds, a pod's account holds or another
// person holds; a name the configuration fixes for the machine, held with no expiry; and a name
// this replica's configuration fixes for an entry, though the machine holds it as an ordinary
// claim. A claim with no actor, as an enrollment's is (BindSession), is refused the machine's name
// too. Each refusal names the holder and whether the configuration holds the name, and leaves the
// row as it was.
func TestAnActingMachineAdmitsOnlyUnderItsOwnLiveName(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	hour := time.Now().Add(time.Hour)
	for session, holder := range map[string]string{
		"other-machine-session": otherMachinePrincipal,
		"pod-session":           accountPrincipal,
		"stranger-session":      strangerPrincipal,
		"reserved-session":      boxMachinePrincipal,
		"enrolled-session":      boxMachinePrincipal,
	} {
		if _, err := s.BindSession(ctx, session, holder, false, hour); err != nil {
			t.Fatalf("%s's claim of %s: %v", holder, session, err)
		}
	}
	if _, err := s.BindSession(ctx, "fixed-session", boxMachinePrincipal, true, hour); err != nil {
		t.Fatalf("the machine entry's fixed claim: %v", err)
	}
	s.Reserved = map[string]string{"reserved-session": daemonPrincipal}
	for _, c := range []struct {
		name, session, holder, actor string
		fixed, enrolment             bool
	}{
		{name: "a name another machine's account holds", session: "other-machine-session", holder: otherMachinePrincipal, actor: boxMachinePrincipal},
		{name: "a name a pod's account holds", session: "pod-session", holder: accountPrincipal, actor: boxMachinePrincipal},
		{name: "a name another person holds", session: "stranger-session", holder: strangerPrincipal, actor: boxMachinePrincipal},
		{name: "a name the configuration fixes for the machine", session: "fixed-session", holder: boxMachinePrincipal, actor: boxMachinePrincipal, fixed: true},
		{name: "a name the configuration fixes for an entry, which the machine holds", session: "reserved-session", holder: boxMachinePrincipal, actor: boxMachinePrincipal, fixed: true},
		{name: "the machine's name, to a claim with no actor", session: "enrolled-session", holder: boxMachinePrincipal, enrolment: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, before, _ := heldBy(t, pool, c.session)
			var err error
			if c.enrolment {
				_, err = s.BindSession(ctx, c.session, personPrincipal, false, hour)
			} else {
				_, err = s.BindExchangeSession(ctx, oauthstore.ExchangeClaim{Session: c.session, Principal: personPrincipal, Expires: hour, Actor: c.actor})
			}
			refusedNaming(t, err, c.session, c.holder, c.fixed)
			if holder, after, _ := heldBy(t, pool, c.session); holder != c.holder || !after.Equal(before) {
				t.Errorf("after the refusal %s is held by %q until %s, want %q until %s, as before", c.session, holder, after, c.holder, before)
			}
		})
	}
}
