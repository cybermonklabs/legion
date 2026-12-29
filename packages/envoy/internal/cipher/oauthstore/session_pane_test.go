package oauthstore_test

import (
	"os"
	"testing"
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
