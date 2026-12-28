package requests

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

// watchDecisionDeletes records each DELETE statement either decisions table receives, from now on,
// by the table's name. It is a statement trigger and not a row one, so a DELETE that matches no
// row is seen as well: before a conversion those tables hold nothing, and a row trigger would see
// nothing whether the statement ran or not.
func watchDecisionDeletes(t *testing.T, m *Machine) func() []string {
	t.Helper()
	ctx := t.Context()
	for _, statement := range []string{
		`create table decision_deletes_seen (name text not null)`,
		`create function see_decision_delete() returns trigger language plpgsql as $$
			begin insert into decision_deletes_seen values (tg_table_name); return null; end $$`,
		`create trigger see_decisions_delete before delete on github_request_decisions
			for each statement execute function see_decision_delete()`,
		`create trigger see_decision_drops_delete before delete on github_request_decision_drops
			for each statement execute function see_decision_delete()`,
	} {
		if _, err := m.Store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("watch the decisions tables: %v", err)
		}
	}
	return func() []string {
		t.Helper()
		rows, err := m.Store.Pool.Query(ctx, `select name from decision_deletes_seen order by name`)
		if err != nil {
			t.Fatalf("read the deletes seen: %v", err)
		}
		defer rows.Close()
		var seen []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			seen = append(seen, name)
		}
		return seen
	}
}

// seedSpentDeviceCode puts one row the OAuth sweep deletes, so a test can tell that the sweeps
// before the decisions one ran.
func seedSpentDeviceCode(t *testing.T, m *Machine) func() bool {
	t.Helper()
	signature := "device-" + t.Name()
	if _, err := m.Store.Pool.Exec(t.Context(), `insert into oauth_device_codes (signature, user_code_signature, request, expires_at)
		values ($1, $1, '{}', now() - interval '2 hours')`, signature); err != nil {
		t.Fatalf("insert a spent device code: %v", err)
	}
	return func() bool {
		t.Helper()
		var left int
		if err := m.Store.Pool.QueryRow(t.Context(), `select count(*) from oauth_device_codes where signature = $1`, signature).Scan(&left); err != nil {
			t.Fatal(err)
		}
		return left == 0
	}
}

func tickOnce(t *testing.T, m *Machine) {
	t.Helper()
	sweeper := &Sweeper{Enrollments: enrollments(t, m.Store), Machine: m, MachineLogins: machineLogins(t, m), OAuth: oauthstore.New(m.Store.Pool)}
	sweeper.Tick(context.Background())
}

// TestAnUnconvertedStoreTakesNoDecisionsSweep holds the sweeper to the rule for a store that has
// not converted: no write of the policy store's before the explicit conversion. A sweep over such
// a store sends neither DELETE of the decisions tables, and every sweep before it still runs. After
// the conversion the same sweep sends both. The two halves are each other's control: a sweep that
// never deleted fails the second, and one that always did fails the first. The planted fault
// requests-sweep-deletes-before-the-conversion takes the condition out, and this test must fail on
// it.
func TestAnUnconvertedStoreTakesNoDecisionsSweep(t *testing.T) {
	t.Parallel()
	t.Run("before the conversion", func(t *testing.T) {
		t.Parallel()
		m, _, _, _ := newFixture(t)
		if !m.Policy.Get().Unconverted() {
			t.Fatal("the fixture's store has converted, so this case says nothing about one that has not")
		}
		seen, swept := watchDecisionDeletes(t, m), seedSpentDeviceCode(t, m)
		tickOnce(t, m)
		if got := seen(); len(got) != 0 {
			t.Fatalf("a sweep over an unconverted store deleted from %v; want no statement on either table", got)
		}
		if !swept() {
			t.Fatal("a sweep over an unconverted store left a spent device code; the other sweeps must run as before")
		}
	})
	t.Run("after the conversion", func(t *testing.T) {
		t.Parallel()
		m := newFieldScene(t, nil).m
		seen, swept := watchDecisionDeletes(t, m), seedSpentDeviceCode(t, m)
		tickOnce(t, m)
		if got, want := seen(), []string{"github_request_decision_drops", "github_request_decisions"}; len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
			t.Fatalf("a sweep over a converted store deleted from %v; want one statement on each of %v", got, want)
		}
		if !swept() {
			t.Fatal("a sweep over a converted store left a spent device code")
		}
	})
}
