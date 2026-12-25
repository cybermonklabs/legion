package oauthstore_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

func registeredActorBinding(t *testing.T, s *oauthstore.Store) oauthstore.ActorBinding {
	t.Helper()
	b, err := s.RegisterActorBinding(context.Background(), oauthstore.ActorBinding{
		Session: "pilot-session", ActorUID: "actor-uid", Generation: 1, Registrar: registrarA, Owner: "theorem-session",
		Thumbprint: "key-thumbprint", Person: "ada@example.com", ProjectScope: "named", Projects: []string{"ACME"},
	})
	if err != nil {
		t.Fatalf("register the binding: %v", err)
	}
	return b
}

// TestActorBindingFirstReadsTakeNoRowLock holds the binding's row lock, as a mint transaction
// does, and reads the binding the way a mint and a renewal first read it, before their checks.
func TestActorBindingFirstReadsTakeNoRowLock(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	b := registeredActorBinding(t, s)
	mint, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mint.Rollback(ctx) }()
	if _, err := mint.Exec(ctx, `select 1 from oauth_actor_bindings where id = $1 for update`, b.ID); err != nil {
		t.Fatalf("hold the binding's row lock: %v", err)
	}
	read, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if got, err := s.ActorBindingForSession(read, b.Session); err != nil || got.ID != b.ID {
		t.Errorf("the read by session while a mint holds the row = %+v, %v; want the binding at once", got, err)
	}
	if got, err := s.LiveActorBinding(read, b.ID); err != nil || got.ID != b.ID {
		t.Errorf("the read by ID while a mint holds the row = %+v, %v; want the binding at once", got, err)
	}
}

// TestTheMintLockHoldsOffAnEnd runs an end's write while a mint transaction holds the binding, so
// the end waits, and a short lock_timeout turns that wait into SQLSTATE 55P03.
func TestTheMintLockHoldsOffAnEnd(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	b := registeredActorBinding(t, s)
	mint, err := s.BeginTX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Rollback(mint) }()
	if _, err := s.LockActorBinding(mint, b.ID); err != nil {
		t.Fatalf("the mint's read of the binding: %v", err)
	}
	end, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = end.Rollback(ctx) }()
	if _, err := end.Exec(ctx, `set local lock_timeout = '200ms'`); err != nil {
		t.Fatal(err)
	}
	_, err = end.Exec(ctx, `update oauth_actor_bindings set ended_at = now() where id = $1 and ended_at is null`, b.ID)
	if err == nil || !strings.Contains(err.Error(), "SQLSTATE 55P03") {
		t.Fatalf("an end's write while the mint holds the binding = %v; want it to wait for the mint's lock (SQLSTATE 55P03)", err)
	}
}
