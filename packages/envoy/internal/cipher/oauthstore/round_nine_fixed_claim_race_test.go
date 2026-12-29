package oauthstore_test

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestFixedClaimWaitingForFirstActorRegistrationCannotTakeItsHold(t *testing.T) {
	for _, row := range []struct {
		name   string
		lapsed bool
	}{{"no previous hold", false}, {"previous hold lapsed", true}} {
		t.Run(row.name, func(t *testing.T) {
			ctx := t.Context()
			s, pool := newStore(t)
			const session = "registration-racing-fixed-claim"
			const pilot = "google:pilot@example.com"
			const other = "google:configured-other@example.com"
			if row.lapsed {
				if _, err := pool.Exec(ctx, `insert into oauth_session_bindings (session, principal, expires_at)
					values ($1, $2, now() - interval '1 second')`, session, pilot); err != nil {
					t.Fatalf("create the lapsed hold: %v", err)
				}
			}

			registration, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = registration.Rollback(ctx) }()
			actor, _, err := s.RegisterActorBinding(oauthstore.WithTx(ctx, registration), oauthstore.ActorBinding{
				Session: session, ActorUID: "actor-uid", Generation: 1, Registrar: registrarA, Owner: "example-session",
				Thumbprint: "key-thumbprint", Person: "ada@example.com", ProjectScope: "named", Projects: []string{"ACME"},
			}, pilot)
			if err != nil {
				t.Fatalf("stage the first actor registration and its hold: %v", err)
			}

			answered := make(chan error, 1)
			go func() {
				_, err := s.BindSession(ctx, session, other, true, time.Now().Add(time.Hour))
				answered <- err
			}()
			registrationPID := registration.Conn().PgConn().PID()
			testwait.UntilBeforeAnswer(t, "the fixed claim waits behind the open actor registration", "the fixed claim", answered, func() ([]int32, bool) {
				waiters := storetest.LockWaitersBehind(t, pool, registrationPID)
				return waiters, len(waiters) == 1
			})
			if err := registration.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-answered; !errors.Is(err, oauthstore.ErrSessionHeld) {
				t.Errorf("after the actor committed, the other account's fixed claim returned %v; want ErrSessionHeld", err)
			}
			if live, err := s.ActorBindingForSession(ctx, session); err != nil || live.ID != actor.ID {
				t.Fatalf("after the wait: actor binding %+v (%v); want the registered actor still live", live, err)
			}
			var holder string
			var forever bool
			if err := pool.QueryRow(ctx, `select principal, expires_at = 'infinity'::timestamptz
				from oauth_session_bindings where session = $1`, session).Scan(&holder, &forever); err != nil || holder != pilot || !forever {
				t.Errorf("after the wait: holder=%q, infinite=%t (%v); want %q with no expiry", holder, forever, err, pilot)
			}
		})
	}
}
