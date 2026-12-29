package oauthstore_test

import (
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// paneWrite is the answer of a pane's registration.
type paneWrite struct {
	stored oauthstore.PaneSessionRegistration
	err    error
}

// TestTwoBrokersThatGiveALegacyNameToDifferentPersonsDoNotBothRegisterIt: a name bound before
// names were bound to a person records its machine and no person, and belongs to the person that
// machine's exchange entry names now (PaneRegistrant.PersonOf). Two brokers whose settings name
// different persons for that machine each read the name with no person and let a write of a
// machine of their own person through, while a third transaction locks the name's row. Once it
// commits, the first write records its person and its registration. The second then finds that
// person recorded: it is refused as the name of another person and writes no registration.
func TestTwoBrokersThatGiveALegacyNameToDifferentPersonsDoNotBothRegisterIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, pool := newStore(t)
	const session, legacy = "legacy-pane", "account:system:serviceaccount:example-ns:example-legacy"
	const first, second = "account:system:serviceaccount:example-ns:example-first", "account:system:serviceaccount:example-ns:example-second"
	const firstPerson, secondPerson = "ada@example.com", "grace@example.com"
	if _, err := pool.Exec(ctx, `insert into pane_session_registrars (session_name, machine) values ($1, $2)`, session, legacy); err != nil {
		t.Fatalf("bind %s to %s and no person, as a broker before migration 0073 left it: %v", session, legacy, err)
	}
	blocker, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback(ctx) }()
	if _, err := blocker.Exec(ctx, `select 1 from pane_session_registrars where session_name = $1 for update`, session); err != nil {
		t.Fatalf("lock the row of %s: %v", session, err)
	}
	blockerPID := blocker.Conn().PgConn().PID()
	register := func(machine, person string) <-chan paneWrite {
		answered := make(chan paneWrite, 1)
		go func() {
			stored, err := s.RegisterPaneSession(ctx, oauthstore.PaneRegistrant{Machine: machine, Person: person, PersonOf: func(string) string { return person }},
				session, "thumbprint-of-"+person, 1)
			answered <- paneWrite{stored, err}
		}()
		return answered
	}
	firstWrite := register(first, firstPerson)
	testwait.UntilBeforeAnswer(t, "the first broker's write waits on the lock of the name's row", "the first broker's write", firstWrite, func() ([]int32, bool) {
		waiting := storetest.LockWaitersBehind(t, pool, blockerPID)
		return waiting, len(waiting) == 1
	})
	secondWrite := register(second, secondPerson)
	testwait.UntilBeforeAnswer(t, "the second broker's write waits behind the first", "the second broker's write", secondWrite, func() ([]int32, bool) {
		waiting := storetest.LockWaitersBehind(t, pool, blockerPID)
		return waiting, len(waiting) == 2
	})
	if err := blocker.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := <-firstWrite; got.err != nil || !got.stored.Applied {
		t.Fatalf("the first broker's write = %+v, %v; want it applied", got.stored, got.err)
	}
	got := <-secondWrite
	var held *oauthstore.PaneSessionHeldError
	if !errors.As(got.err, &held) || held.Bound || held.Holder != legacy || held.Person != firstPerson {
		t.Fatalf("the second broker's write = %+v, %v; want *oauthstore.PaneSessionHeldError naming %s and %s", got.stored, got.err, legacy, firstPerson)
	}
	var person string
	if err := pool.QueryRow(ctx, `select coalesce(person, '') from pane_session_registrars where session_name = $1`, session).Scan(&person); err != nil || person != firstPerson {
		t.Fatalf("%s records the person %q (%v), want %s", session, person, err, firstPerson)
	}
	var machines []string
	if err := pool.QueryRow(ctx, `select coalesce(array_agg(machine order by machine), '{}') from oauth_pane_sessions where session = $1`, session).Scan(&machines); err != nil ||
		!slices.Equal(machines, []string{first}) {
		t.Fatalf("the registrations of %s are those of %v (%v), want only %s's", session, machines, err, first)
	}
}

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
