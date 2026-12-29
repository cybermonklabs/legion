package oauthstore_test

import (
	"os"
	"testing"
)

func TestHolderMigrationDoesNotAdoptAnotherConfigurationsFixedHold(t *testing.T) {
	ctx := t.Context()
	s, pool := newStore(t)
	binding := registeredActorBinding(t, s)
	const other = "google:another-config@example.com"
	if changed, err := pool.Exec(ctx, `update oauth_session_bindings set expires_at = now() - interval '1 second'
		where session = $1 and principal = 'google:pilot@example.com'`, binding.Session); err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("model the lapse of the pilot's hold after the older pass: %d rows, %v", changed.RowsAffected(), err)
	}
	if left, err := s.ReserveSessions(ctx, map[string]string{binding.Session: other}); err != nil || len(left) != 0 {
		t.Fatalf("reserve the lapsed name from the other configuration: left %v, %v", left, err)
	}

	assertHold := func(when string, wantFinite bool) {
		t.Helper()
		var principal string
		var finite, live bool
		if err := pool.QueryRow(ctx, `select principal, isfinite(expires_at), expires_at > now()
			from oauth_session_bindings where session = $1`, binding.Session).Scan(&principal, &finite, &live); err != nil {
			t.Fatalf("%s: read the hold: %v", when, err)
		}
		if principal != other || finite != wantFinite || !live {
			t.Fatalf("%s: principal=%q, finite=%t, live=%t; want principal=%q, finite=%t, live=true", when, principal, finite, live, other, wantFinite)
		}
	}
	assertHold("after the other configuration fixed the name", false)

	if _, err := pool.Exec(ctx, `alter table oauth_actor_bindings drop column holder`); err != nil {
		t.Fatalf("model the pre-migration actor row: %v", err)
	}
	migration, err := os.ReadFile("../store/migrations/0075_oauth_actor_bindings_holder.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(migration)); err != nil {
		t.Fatalf("apply the actual migration: %v", err)
	}
	var named string
	if err := pool.QueryRow(ctx, `select coalesce(holder, '') from oauth_actor_bindings
		where id = $1 and ended_at is null`, binding.ID).Scan(&named); err != nil {
		t.Fatalf("read the backfilled holder of the still-live actor: %v", err)
	}
	if named == other {
		t.Errorf("migration named the other configuration's principal %q on the actor binding", named)
	}

	if changed, err := pool.Exec(ctx, `update oauth_session_bindings set expires_at = now() + interval '90 days'
		where session = $1 and expires_at = 'infinity'::timestamptz`, binding.Session); err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("model the release statement of an omitting pre-rule broker: %d rows, %v", changed.RowsAffected(), err)
	}
	assertHold("after the old omitting broker's pass", true)
	if _, err := s.ReserveSessions(ctx, nil); err != nil {
		t.Fatalf("run the patched omitting broker's pass: %v", err)
	}
	assertHold("after the patched omitting broker's pass", true)
}
