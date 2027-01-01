package oauthstore_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
)

func registeredActorBinding(t *testing.T, s *oauthstore.Store) oauthstore.ActorBinding {
	t.Helper()
	b, _, err := s.RegisterActorBinding(context.Background(), oauthstore.ActorBinding{
		Session: "pilot-session", ActorUID: "actor-uid", Generation: 1, Registrar: registrarA, Owner: "example-session",
		Thumbprint: "key-thumbprint", Person: "ada@example.com", ProjectScope: "named", Projects: []string{"ACME"},
	}, "google:pilot@example.com")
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

// TestAnEndTurnsOffTheTokenOfAMintItWaitedOn ends the binding while a mint holds it: the end waits
// on the mint's lock, the mint commits its token, and the end must turn that token off. It holds
// under a REPEATABLE READ database default too, since a snapshot taken before the wait would not
// hold the token, and on the first mint, which also marks the binding bootstrapped.
func TestAnEndTurnsOffTheTokenOfAMintItWaitedOn(t *testing.T) {
	for _, isolation := range []string{"read committed", "repeatable read"} {
		for _, first := range []bool{true, false} {
			name := "database default " + isolation + ", a later mint"
			if first {
				name = "database default " + isolation + ", the first mint"
			}
			t.Run(name, func(t *testing.T) {
				ctx := context.Background()
				s, pool := newStoreDefaulting(t, isolation)
				b := registeredActorBinding(t, s)
				mintToken := func(ctx context.Context, signature string) {
					t.Helper()
					locked, err := s.LockActorBinding(ctx, b.ID)
					if err != nil {
						t.Fatalf("the mint's read of the binding: %v", err)
					}
					tx, _ := oauthstore.TxFrom(ctx)
					if _, err := tx.Exec(ctx, `insert into oauth_access_tokens (signature, request_id, request, expires_at)
						values ($1, $1, '{}', now() + interval '1 hour')`, signature); err != nil {
						t.Fatalf("write the access token %s: %v", signature, err)
					}
					if err := s.TrackActorToken(ctx, locked, signature); err != nil {
						t.Fatalf("record the access token %s on the binding: %v", signature, err)
					}
				}
				if !first {
					earlier, err := s.BeginTX(ctx)
					if err != nil {
						t.Fatal(err)
					}
					mintToken(earlier, "earlier-token")
					if err := s.Commit(earlier); err != nil {
						t.Fatal(err)
					}
				}
				mint, err := s.BeginTX(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = s.Rollback(mint) }()
				mintToken(mint, "raced-token")
				ended := make(chan error, 1)
				go func() { ended <- s.EndActorBinding(ctx, b) }()
				holder, _ := oauthstore.TxFrom(mint)
				storetest.AwaitLockWaiters(t, pool, holder, 1)
				if err := s.Commit(mint); err != nil {
					t.Fatalf("commit the mint: %v", err)
				}
				if err := <-ended; err != nil {
					t.Fatalf("the end that waited on the mint = %v; want it to end the binding", err)
				}
				var active bool
				if err := pool.QueryRow(ctx, `select active from oauth_access_tokens where signature = 'raced-token'`).Scan(&active); err != nil || active {
					t.Errorf("the token the mint committed while the end waited is active=%t (%v); want it turned off", active, err)
				}
				if err := s.EndActorBinding(ctx, b); err != nil {
					t.Fatalf("the end that is asked for again = %v; want it answered as the first one", err)
				}
				if left, want := storetest.EndedRights(t, pool), []string{"binding " + b.ID + " binding_ended"}; !slices.Equal(left, want) {
					t.Errorf("the ended rights are %q; want %q", left, want)
				}
			})
		}
	}
}
