package oauthstore_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

func TestRound6ReserveKeepsAnotherPrincipalsLiveExpiry(t *testing.T) {
	const registrarHolder = "google:pilot@example.com"
	for _, row := range []struct {
		name                       string
		samePerson, configuredPair bool
	}{
		{name: "store-pair"},
		{name: "same-person", samePerson: true},
		{name: "configured-pair", configuredPair: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := t.Context()
			s, pool := newStore(t)
			binding := registeredActorBinding(t, s)
			if changed, err := pool.Exec(ctx, `update oauth_session_bindings set expires_at = now() + interval '90 days' where session = $1`, binding.Session); err != nil || changed.RowsAffected() != 1 {
				t.Fatalf("give the pilot hold a finite expiry: %d rows, %v", changed.RowsAffected(), err)
			}
			hour := time.Now().Add(time.Hour)
			claim := oauthstore.ExchangeClaim{Session: binding.Session, Principal: otherPrincipal, Expires: hour}
			currentHolder := registrarHolder
			switch {
			case row.samePerson:
				if _, err := s.BindExchangeSession(ctx, oauthstore.ExchangeClaim{Session: binding.Session, Principal: registrarHolder, Expires: hour, Pane: true}); err != nil {
					t.Fatalf("the holder claims its own finite hold through a pane: %v", err)
				}
				claim.SamePerson, claim.Pane = registrarHolder, true
			case row.configuredPair:
				if changed, err := pool.Exec(ctx, `update oauth_session_bindings set expires_at = now() - interval '1 second' where session = $1`, binding.Session); err != nil || changed.RowsAffected() != 1 {
					t.Fatalf("age the pilot hold past its expiry: %d rows, %v", changed.RowsAffected(), err)
				}
				currentHolder = accountPrincipal
				if _, err := s.BindSession(ctx, binding.Session, currentHolder, false, hour); err != nil {
					t.Fatalf("the first service account takes over the expired hold: %v", err)
				}
				s.SetSessionPairs([][2]string{{currentHolder, otherPrincipal}})
			default:
				s.SetSessionPairs([][2]string{{currentHolder, otherPrincipal}})
			}
			if from, expiry, permanent := heldBy(t, pool, binding.Session); from != currentHolder || permanent || !expiry.After(time.Now()) {
				t.Fatalf("prior hold = %s, %s, permanent=%t; want the live finite hold of %s", from, expiry, permanent, currentHolder)
			}
			take, err := s.BindExchangeSession(ctx, claim)
			if err != nil || take.From != currentHolder || take.SamePerson != row.samePerson {
				t.Fatalf("claim of a live hold = %+v, %v; want a take from %q, same-person=%t", take, err, currentHolder, row.samePerson)
			}
			beforeOwner, beforeExpiry, permanent := heldBy(t, pool, binding.Session)
			if beforeOwner != otherPrincipal || permanent || !beforeExpiry.After(time.Now()) {
				t.Fatalf("after the take, hold = %s, %s, permanent=%t; want the other principal's live finite hold", beforeOwner, beforeExpiry, permanent)
			}
			if _, err := s.ReserveSessions(ctx, nil); err != nil {
				t.Fatalf("reservation pass: %v", err)
			}
			if owner, expiry, permanent := heldBy(t, pool, binding.Session); owner != beforeOwner || permanent || !expiry.Equal(beforeExpiry) {
				t.Errorf("after the pass, hold = %s, %s, permanent=%t; want %s with the unchanged expiry %s", owner, expiry, permanent, beforeOwner, beforeExpiry)
			}
			if live, err := s.ActorBindingForSession(ctx, binding.Session); err != nil || live.ID != binding.ID {
				t.Fatalf("live binding after the pass = %s, %v; want %s", live.ID, err, binding.ID)
			}
		})
	}
}
