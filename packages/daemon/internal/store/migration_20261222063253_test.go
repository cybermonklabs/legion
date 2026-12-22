package store

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const launchFromVersion = 20261222063253

func TestTheUpgradeKeepsOldClaimWritesDistinguishableFromNewOnes(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, stoppedStartRowVersion)
	// The previous daemon names every column it writes. It neither sets the new columns on insert
	// nor replaces their values when it updates a claim already on the upgraded database.
	const oldWrite = `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, deaths, prompt_failures, prompt_retires, uncertain_streak, last_start_row)
		values ('legion-legion-legion-209-' || $1, 'legion', 'LEGION-209', 'LEGION-209', $1, 2, '', '', $2, 0, 0, 0, 0, 0, 19)
		on conflict (token) do update set state = excluded.state, last_start_row = excluded.last_start_row`
	writeOld := func(role, state string) {
		t.Helper()
		if _, err := st.Pool().Exec(t.Context(), oldWrite, role, state); err != nil {
			t.Fatal(err)
		}
	}
	writeOld("implementer", "launching")
	migrateThrough(t, st, launchFromVersion)
	applyVersion(t, st, startFenceVersion)
	writeOld("reviewer", "queued")
	writeOld("implementer", "launching")
	writeOld("reviewer", "launching")
	writeOld("tester", "queued")
	fresh := tmuxClaim("legion-legion-legion-210-implementer")
	fresh.State, fresh.Locator = supervise.StateQueued, nil
	if _, err := st.PutClaim(t.Context(), fresh); err != nil {
		t.Fatal(err)
	}
	const pairs = `select token || ' ' || quote_literal(launch_origin) || ' ' || launch_start_row::text from claims order by token`
	if got, want := rowsAsText(t, st, pairs), []string{
		"legion-legion-legion-209-implementer 'legacy' 0", "legion-legion-legion-209-reviewer 'legacy' 0",
		"legion-legion-legion-209-tester 'legacy' 0", "legion-legion-legion-210-implementer '' 0",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("claims after the upgrade and writes = %q, want %q", got, want)
	}
	queued, found, err := st.ReadClaim(t.Context(), "legion-legion-legion-209-tester")
	if err != nil || !found || queued.UnfinishedLaunch() || queued.OwedBootRelaunch() || queued.LaunchFrom != (supervise.LaunchFrom{}) {
		t.Fatalf("an old ordinary queued claim is not recoverable: found %t, claim %+v, error %v", found, queued, err)
	}

	block := wayBackOf(t, launchFromVersion, "the launch's origin")
	for range 2 {
		if err := runWayBack(t, st, block); err != nil {
			t.Fatal(err)
		}
	}
	if cols := rowsAsText(t, st, `select column_name::text from information_schema.columns
		where table_name = 'claims' and column_name in ('launch_origin', 'launch_start_row')`); len(cols) != 0 {
		t.Fatalf("the way back left launch columns %q", cols)
	}
	writeOld("tester", "launching")
	if ran := migrateThrough(t, st, launchFromVersion); ran != 1 {
		t.Fatalf("roll forward applied %d migrations, want the launch's origin reapplied", ran)
	}
	if got, want := rowsAsText(t, st, pairs), []string{
		"legion-legion-legion-209-implementer 'legacy' 0", "legion-legion-legion-209-reviewer 'legacy' 0",
		"legion-legion-legion-209-tester 'legacy' 0", "legion-legion-legion-210-implementer 'legacy' 0",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("claims after the roll forward = %q, want %q", got, want)
	}
}

func TestLaunchOriginAndStartRowRoundTripThroughTheClaimAndTheLateGate(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	// Every migration, not only through the start fence's: the late gate (AdmitTry) reads the
	// issue's Dispatch backlog columns, which a later migration adds (20261222085059_dispatch_backlog).
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	c := tmuxClaim(claim.Token("legion-LEGION-209-implementer"))
	c.State, c.Locator, c.LastStartRow = supervise.StateLaunching, nil, 19
	owed := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		state supervise.ClaimState
		owed  time.Time
		pair  supervise.LaunchFrom
	}{
		{supervise.StateLaunching, time.Time{}, supervise.LaunchFrom{Origin: "started", StartRow: 7}},
		{supervise.StateQueued, owed, supervise.LaunchFrom{Origin: "started", StartRow: 7}},
		{supervise.StateLaunching, time.Time{}, supervise.LaunchFrom{Origin: "asked"}},
		{supervise.StateQueued, time.Time{}, supervise.LaunchFrom{}},
	} {
		c.State, c.RelaunchOwedAt, c.LaunchFrom = tc.state, tc.owed, tc.pair
		if _, err := st.PutClaim(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		got, found, err := st.ReadClaim(t.Context(), c.Token)
		if err != nil || !found || got.LaunchFrom != tc.pair || got.LastStartRow != 19 {
			t.Fatalf("claim in %s: pair %+v, last start %d, found %t, error %v; want pair %+v and last start 19", tc.state, got.LaunchFrom, got.LastStartRow, found, err, tc.pair)
		}
		// Pass a token alone: the gate's query must return the stored pair, not its caller's fields.
		facts, err := st.AdmitTry(t.Context(), c.Token)
		if err != nil || facts.LaunchFrom != tc.pair {
			t.Fatalf("late read in %s: pair %+v, error %v; want %+v", tc.state, facts.LaunchFrom, err, tc.pair)
		}
	}
}
