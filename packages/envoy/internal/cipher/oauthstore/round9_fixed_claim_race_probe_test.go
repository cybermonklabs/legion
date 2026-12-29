package oauthstore_test

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRound9FixedClaimWaitingOnRegistrationRespectsActorHolder(t *testing.T) {
	const pilot = "google:pilot@example.com"
	for _, row := range []struct {
		name   string
		legacy bool
	}{{name: "first-registration"}, {name: "legacy-exact-retry", legacy: true}} {
		t.Run(row.name, func(t *testing.T) {
			ctx := t.Context()
			s, pool := newStore(t)
			grant := oauthstore.ActorBinding{
				Session: "pilot-session", ActorUID: "actor-uid", Generation: 1, Registrar: registrarA, Owner: "example-session",
				Thumbprint: "key-thumbprint", Person: "ada@example.com", ProjectScope: "named", Projects: []string{"ACME"},
			}
			if row.legacy {
				grant = registeredActorBinding(t, s)
				if _, err := pool.Exec(ctx, `update oauth_actor_bindings set holder = null where id = $1`, grant.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := pool.Exec(ctx, `update oauth_session_bindings set expires_at = now() - interval '1 second' where session = $1`, grant.Session); err != nil {
					t.Fatal(err)
				}
			}
			registration, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = registration.Rollback(ctx) }()
			binding, _, err := s.RegisterActorBinding(oauthstore.WithTx(ctx, registration), grant, pilot)
			if err != nil || binding.ID == "" || (row.legacy && binding.ID != grant.ID) {
				t.Fatalf("stage actor registration: binding=%s err=%v", binding.ID, err)
			}
			answered := make(chan error, 1)
			go func() {
				_, err := s.BindExchangeSession(ctx, oauthstore.ExchangeClaim{Session: grant.Session, Principal: otherPrincipal, Fixed: true, Expires: time.Now().Add(time.Hour)})
				answered <- err
			}()
			testwait.UntilBeforeAnswer(t, "fixed exchange waits on the registration", "fixed exchange", answered, func() ([]int32, bool) {
				waiting := storetest.LockWaitersBehind(t, pool, registration.Conn().PgConn().PID())
				return waiting, len(waiting) == 1
			})
			if err := registration.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "fixed exchange after the actor registration commits", answered); !errors.Is(err, oauthstore.ErrSessionHeld) {
				t.Errorf("fixed claim after actor registration committed = %v; want ErrSessionHeld", err)
			}
			if holder, _, permanent := heldBy(t, pool, grant.Session); holder != pilot || !permanent {
				t.Errorf("hold after the fixed claim = %q permanent=%t; want the pilot's permanent hold", holder, permanent)
			}
			var liveHolder string
			if err := pool.QueryRow(ctx, `select holder from oauth_actor_bindings where id = $1 and ended_at is null`, binding.ID).Scan(&liveHolder); err != nil || liveHolder != pilot {
				t.Fatalf("actor holder after the claim = %q, %v; want %q on the live binding", liveHolder, err, pilot)
			}
		})
	}
}
