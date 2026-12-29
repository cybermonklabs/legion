package oauthstore_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

func TestRound6ReserveKeepsAnotherPrincipalsLiveExpiry(t *testing.T) {
	const registrarHolder = "google:pilot@example.com"
	for _, samePerson := range []bool{false, true} {
		name := "pair"
		if samePerson {
			name = "same-person"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			s, pool := newStore(t)
			binding := registeredActorBinding(t, s)
			if changed, err := pool.Exec(ctx, `update oauth_session_bindings set expires_at = now() + interval '90 days' where session = $1`, binding.Session); err != nil || changed.RowsAffected() != 1 {
				t.Fatalf("give the pilot hold a finite expiry: %d rows, %v", changed.RowsAffected(), err)
			}
			hour := time.Now().Add(time.Hour)
			claim := oauthstore.ExchangeClaim{Session: binding.Session, Principal: otherPrincipal, Expires: hour}
			if samePerson {
				if _, err := s.BindExchangeSession(ctx, oauthstore.ExchangeClaim{Session: binding.Session, Principal: registrarHolder, Expires: hour, Pane: true}); err != nil {
					t.Fatalf("the holder claims its own finite hold through a pane: %v", err)
				}
				claim.SamePerson, claim.Pane = registrarHolder, true
			} else {
				s.SetSessionPairs([][2]string{{registrarHolder, otherPrincipal}})
			}
			if from, expiry, permanent := heldBy(t, pool, binding.Session); from != registrarHolder || permanent || !expiry.After(time.Now()) {
				t.Fatalf("prior hold = %s, %s, permanent=%t; want the registrar's live finite hold", from, expiry, permanent)
			}
			take, err := s.BindExchangeSession(ctx, claim)
			if err != nil || take.From != registrarHolder || take.SamePerson != samePerson {
				t.Fatalf("claim of a live hold = %+v, %v; want a take from %q, same-person=%t", take, err, registrarHolder, samePerson)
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
