package oauthstore_test

import (
	"context"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The migration that adds oauth_session_bindings.pane marks a binding held through a pane's trade
// where its principal is the machine that first registered the name's panes and no pod-session
// registration names the name, and no other binding. A row an earlier build writes, naming no
// pane, is held through no pane's trade.
func TestThePaneMigrationMarksTheNamesAMachineHoldsThroughItsPanes(t *testing.T) {
	t.Parallel()
	_, pool := newStore(t)
	const machine = "account:system:serviceaccount:example-ns:example-daemon"
	if _, err := pool.Exec(t.Context(), `alter table oauth_session_bindings drop column pane`); err != nil {
		t.Fatalf("put oauth_session_bindings back to its schema before the migration: %v", err)
	}
	for _, row := range []struct{ session, holder, paneMachine, podRegistrar string }{
		{"pane-held", machine, machine, ""},
		{"pane-held-by-another", accountPrincipal, machine, ""},
		{"pane-and-pod", machine, machine, "system:serviceaccount:legion-system:legion-daemon"},
		{"no-pane", machine, "", ""},
	} {
		if _, err := pool.Exec(t.Context(), `insert into oauth_session_bindings (session, principal, expires_at) values ($1, $2, now() + interval '1 day')`, row.session, row.holder); err != nil {
			t.Fatalf("write the binding of %s: %v", row.session, err)
		}
		if row.paneMachine != "" {
			if _, err := pool.Exec(t.Context(), `insert into pane_session_registrars (session_name, machine) values ($1, $2)`, row.session, row.paneMachine); err != nil {
				t.Fatalf("write the pane registrar of %s: %v", row.session, err)
			}
		}
		if row.podRegistrar != "" {
			if _, err := pool.Exec(t.Context(), `insert into pod_session_registrars (session_name, registrar) values ($1, $2)`, row.session, row.podRegistrar); err != nil {
				t.Fatalf("write the pod registrar of %s: %v", row.session, err)
			}
		}
	}
	migration, err := os.ReadFile("../store/migrations/0074_oauth_session_bindings_pane.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), string(migration)); err != nil {
		t.Fatalf("apply 0074: %v", err)
	}
	if _, err := pool.Exec(t.Context(), `insert into oauth_session_bindings (session, principal, expires_at) values ('earlier-build', $1, now() + interval '1 day')`, machine); err != nil {
		t.Fatalf("an earlier build's insert, naming no pane: %v", err)
	}
	want := map[string]bool{"pane-held": true, "pane-held-by-another": false, "pane-and-pod": false, "no-pane": false, "earlier-build": false}
	rows, err := pool.Query(t.Context(), `select session, pane from oauth_session_bindings`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]bool{}
	for rows.Next() {
		var session string
		var pane bool
		if err := rows.Scan(&session, &pane); err != nil {
			t.Fatal(err)
		}
		got[session] = pane
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for session, pane := range want {
		if marked, ok := got[session]; !ok || marked != pane {
			t.Errorf("after 0074 the binding of %s is held through a pane's trade = %t (present %t), want %t", session, marked, ok, pane)
		}
	}
}

func TestAnOlderPaneRegistrationKeepsTheConcurrentFirstLease(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	ctx := testwait.Context(t)
	const machine, person, session = "google:example-box@example-project.iam.gserviceaccount.com", "ada@example.com", "pane-first-lease"
	const newerKey, olderKey = "newer-pane-key", "older-pane-key"
	registrant := oauthstore.PaneRegistrant{Machine: machine, Person: person}
	if _, err := pool.Exec(ctx, `insert into pane_session_registrars (session_name, machine, person) values ($1, $2, $3)`, session, machine, person); err != nil {
		t.Fatalf("bind the pane name without a lease: %v", err)
	}
	if _, err := pool.Exec(ctx, `create function hold_first_pane_lease() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock(hashtextextended('test first pane lease', 0));
			return new;
		end;
		$$`); err != nil {
		t.Fatalf("create the fixture function that pauses generation 2: %v", err)
	}
	if _, err := pool.Exec(ctx, `create trigger hold_first_pane_lease after insert on oauth_pane_sessions
		for each row when (new.generation = 2) execute function hold_first_pane_lease()`); err != nil {
		t.Fatalf("create the fixture trigger that pauses generation 2: %v", err)
	}
	barrier, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer barrier.Rollback(context.Background())
	if _, err := barrier.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('test first pane lease', 0))`); err != nil {
		t.Fatalf("hold the generation 2 insert before commit: %v", err)
	}

	type result struct {
		lease oauthstore.PaneSessionRegistration
		err   error
	}
	register := func(generation int64, key string) <-chan result {
		done := make(chan result, 1)
		go func() {
			lease, err := s.RegisterPaneSession(ctx, registrant, session, key, generation)
			done <- result{lease, err}
		}()
		return done
	}
	newer := register(2, newerKey)
	inserted := testwait.UntilBeforeAnswer(t, "generation 2 to wait after inserting the first lease", "generation 2", newer, func() ([]int32, bool) {
		waiting := storetest.LockWaitersBehind(t, pool, barrier.Conn().PgConn().PID())
		return waiting, len(waiting) == 1
	})
	older := register(1, olderKey)
	testwait.UntilBeforeAnswer(t, "generation 1 to wait behind the generation 2 backend", "generation 1", older, func() ([]int32, bool) {
		waiting := storetest.LockWaitersBehind(t, pool, uint32(inserted[0]))
		return waiting, len(waiting) == 1
	})
	if err := barrier.Rollback(ctx); err != nil {
		t.Fatalf("let generation 2 commit its insert: %v", err)
	}
	first := testwait.Receive(t, "the generation 2 write to finish", newer)
	late := testwait.Receive(t, "the generation 1 write to finish", older)
	if first.err != nil || !first.lease.Applied || first.lease.Generation != 2 || first.lease.JKT != newerKey || first.lease.ExpiresAt.IsZero() {
		t.Fatalf("the first lease write at generation 2 = %+v, %v; want generation 2 applied with its own key and expiry", first.lease, first.err)
	}
	if late.err != nil || late.lease.Applied || late.lease.Generation != 2 || late.lease.JKT != newerKey ||
		late.lease.Replaced != "" || !late.lease.ExpiresAt.Equal(first.lease.ExpiresAt) {
		t.Errorf("generation 1 answered %+v, %v; want the unapplied generation 2 lease with key %q and expiry %s", late.lease, late.err, newerKey, first.lease.ExpiresAt)
	}
	var saved oauthstore.PaneSessionRegistration
	if err := pool.QueryRow(ctx, `select generation, jkt, expires_at from oauth_pane_sessions where machine = $1 and session = $2`,
		machine, session).Scan(&saved.Generation, &saved.JKT, &saved.ExpiresAt); err != nil {
		t.Fatalf("read the committed lease: %v", err)
	}
	if saved.Generation != 2 || saved.JKT != newerKey || !saved.ExpiresAt.Equal(first.lease.ExpiresAt) {
		t.Errorf("the committed lease = %+v; want generation 2 with key %q and expiry %s", saved, newerKey, first.lease.ExpiresAt)
	}
}
