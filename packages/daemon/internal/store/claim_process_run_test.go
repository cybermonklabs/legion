package store

import (
	"reflect"
	"testing"
)

// The newest run of a claim's issue it ran a process in (supervise.Claim.ProcessRun) is written
// with the claim and read back as written, a later write's run replacing an earlier one.
func TestAClaimsProcessRunRoundTrips(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	c := tmuxClaim("legion-legion-legion-209-implementer")
	for _, run := range []uint64{0, 7, 9} {
		c.ProcessRun = run
		if err := st.PutClaim(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		if got := onlyClaim(t, st); got.ProcessRun != run {
			t.Fatalf("the claim written with process run %d reads back %d", run, got.ProcessRun)
		}
	}
}

// The upgrade stamps a claim with its issue's current run for its role — a tree root's architect
// the tree's run, every other claim its issue's generation — where the store records a turn of
// the claim in that run: the confirmed delivery it last retired (serving_generation), a pending
// delivery a turn confirmed or a death interrupted, or an entry handshake a turn confirmed, each
// of a generation at or above the run. A claim whose facts are all of an earlier run keeps 0,
// whatever rows of claim_launches it has, and so does one whose pending task or handshake no turn
// confirmed, and one whose issue the record does not hold; a claim with no row of claim_launches
// is stamped by its facts alone. The way back drops the column, twice over, and an earlier writer
// goes on; the roll forward stamps the claims again.
//
// Negative controls: a stamp that tests for a row of claim_launches fails the rows of the
// re-admitted root's architect, the worker before its next change, the unconfirmed delivery and the
// queued handshake, which it stamps, and the rows of the root's implementer, the child's architect,
// the reviewer, the tester and LEGION-400's architect, which it leaves at 0; one that reads the
// issue's generation as a tree root's architect's run fails LEGION-208's and LEGION-400's
// architects; one that compares a root architect's facts with the issue's generation fails
// LEGION-400's architect; one that drops the run test of any one fact fails the worker before its
// next change; one that counts a pending delivery no turn confirmed or interrupted fails the
// merger, and one that counts only confirmed ones fails the reviewer; one that counts a queued
// handshake fails the planner; one that reads tree_generation as every architect's run fails the
// child's architect; one that stamps a claim of an issue the record does not hold fails LEGION-210's
// tester.
func TestTheClaimProcessRunUpgradeStampsEveryClaimThatRanAndItsWayBackDropsIt(t *testing.T) {
	t.Parallel()
	const version = 20261212100326
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, tree_generation, status, rank, last_dispatch_seq) values
		('LEGION-208', 'LEGION-208', 'legion', 'a root whose next change raised its generation', 'implementing', 5, 3, 'in_progress', '000208', 0),
		('LEGION-209', 'LEGION-208', 'legion', 'a child whose next changes raised its generation', 'implementing', 4, 2, 'in_progress', '000209', 0),
		('LEGION-300', 'LEGION-300', 'legion', 'a root re-admitted at generation 7', 'implementing', 7, 7, 'in_progress', '000300', 0),
		('LEGION-400', 'LEGION-400', 'legion', 'a root whose next changes raised its generation twice', 'implementing', 6, 4, 'in_progress', '000400', 0)`,
		`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak,
		serving_generation, handshake_generation, handshake_queued_at, handshake_confirmed_at) values
		-- The tree root's architect: its last retired turn is at the issue's generation, 5, above the tree's run, 3.
		('legion-legion-legion-208-architect', 'legion', 'LEGION-208', 'LEGION-208', 'architect', 2, '', '', 'suspended', 0, 0, 0, 0, 5, 0, null, null),
		-- A root's worker with no row of claim_launches, launched before they were written: its last retired turn is of the run.
		('legion-legion-legion-208-implementer', 'legion', 'LEGION-208', 'LEGION-208', 'implementer', 1, '', '', 'suspended', 0, 0, 0, 0, 5, 0, null, null),
		-- A child's own architect with no row of claim_launches: a confirmed handshake of the child's run.
		('legion-legion-legion-209-architect', 'legion', 'LEGION-208', 'LEGION-209', 'architect', 1, '', '', 'suspended', 0, 0, 0, 0, 0, 4, now(), now()),
		-- A worker that ran only before its issue's next change: every fact is of generation 3, and it has launch rows.
		('legion-legion-legion-209-implementer', 'legion', 'LEGION-208', 'LEGION-209', 'implementer', 1, '', '', 'suspended', 0, 0, 0, 0, 3, 3, now(), now()),
		-- A pending task of the run that no turn confirmed or interrupted, after a launch: the case the store cannot settle.
		('legion-legion-legion-209-merger', 'legion', 'LEGION-208', 'LEGION-209', 'merger', 1, '', '', 'suspended', 0, 0, 0, 0, 0, 0, null, null),
		-- A handshake of the run queued and never confirmed, after a launch.
		('legion-legion-legion-209-planner', 'legion', 'LEGION-208', 'LEGION-209', 'planner', 1, '', '', 'queued', 0, 0, 0, 0, 0, 4, now(), null),
		-- No row of claim_launches: a pending task of the run a death interrupted in a turn, never confirmed.
		('legion-legion-legion-209-reviewer', 'legion', 'LEGION-208', 'LEGION-209', 'reviewer', 1, '', '', 'suspended', 0, 0, 0, 0, 0, 0, null, null),
		-- No row of claim_launches: a pending task of the run a turn confirmed.
		('legion-legion-legion-209-tester', 'legion', 'LEGION-208', 'LEGION-209', 'tester', 1, '', '', 'suspended', 0, 0, 0, 0, 0, 0, null, null),
		-- A claim of an issue the record does not hold, with facts and launch rows.
		('legion-legion-legion-210-tester', 'legion', 'LEGION-210', 'LEGION-210', 'tester', 1, '', '', 'suspended', 0, 0, 0, 0, 1, 1, now(), now()),
		-- A re-admitted root's architect: every fact is of the earlier run, below the tree's run, 7, and it has launch rows.
		('legion-legion-legion-300-architect', 'legion', 'LEGION-300', 'LEGION-300', 'architect', 2, '', '', 'suspended', 0, 0, 0, 0, 4, 4, now(), now()),
		-- A tree root's architect with no row of claim_launches: a confirmed handshake at 5, in the tree's run, 4, below the issue's generation, 6.
		('legion-legion-legion-400-architect', 'legion', 'LEGION-400', 'LEGION-400', 'architect', 1, '', '', 'suspended', 0, 0, 0, 0, 0, 5, now(), now())`,
		`insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, confirmed_at, interrupted, generation) values
		('legion-legion-legion-209-implementer', 'delivery-209-implementer', 'implement', now(), null, true, 3),
		('legion-legion-legion-209-merger', 'delivery-209-merger', 'merge', now(), null, false, 4),
		('legion-legion-legion-209-reviewer', 'delivery-209-reviewer', 'review', now(), null, true, 4),
		('legion-legion-legion-209-tester', 'delivery-209-tester', 'test', now(), now(), false, 4)`,
		`insert into claim_launches (claim, generation) values
		('legion-legion-legion-208-architect', 1), ('legion-legion-legion-208-architect', 2),
		('legion-legion-legion-209-implementer', 1), ('legion-legion-legion-209-merger', 1),
		('legion-legion-legion-209-planner', 1), ('legion-legion-legion-210-tester', 1),
		('legion-legion-legion-300-architect', 1), ('legion-legion-legion-300-architect', 2)`)
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	const stamps = `select token || ' ' || process_run from claims order by token`
	want := []string{
		"legion-legion-legion-208-architect 3",   // the tree's run, though its fact is at the issue's generation
		"legion-legion-legion-208-implementer 5", // no launch row: the root's own generation, by its retired turn
		"legion-legion-legion-209-architect 4",   // a child's own architect: the child's generation, by its handshake
		"legion-legion-legion-209-implementer 0", // ran only before its issue's next change
		"legion-legion-legion-209-merger 0",      // its pending task of the run no turn confirmed or interrupted
		"legion-legion-legion-209-planner 0",     // its handshake of the run queued, never confirmed
		"legion-legion-legion-209-reviewer 4",    // its pending task of the run interrupted
		"legion-legion-legion-209-tester 4",      // its pending task of the run confirmed
		"legion-legion-legion-210-tester 0",      // an issue the record does not hold
		"legion-legion-legion-300-architect 0",   // ran only before its root's re-admission
		"legion-legion-legion-400-architect 4",   // the tree's run, by a fact below the issue's generation
	}
	if got := rowsAsText(t, st, stamps); !reflect.DeepEqual(got, want) {
		t.Fatalf("the upgrade stamped %v, want %v", got, want)
	}

	const columns = `select count(*)::text from information_schema.columns where table_schema = current_schema()
		and table_name = 'claims' and column_name = 'process_run'`
	block := wayBackOf(t, version, "the release that records the run a claim ran a process in")
	for _, run := range []string{"first", "second"} {
		execAll(t, st, block)
		if got := rowsAsText(t, st, columns); !reflect.DeepEqual(got, []string{"0"}) {
			t.Fatalf("the %s way back left process_run: %v", run, got)
		}
	}
	// An earlier writer goes on after the way back: the planner's worker confirms a task of the run
	// and its turn retires it, which records the run it served, and the roll forward reads it.
	execAll(t, st, `update claims set serving_generation = 4, state = 'idle' where token = 'legion-legion-legion-209-planner'`)
	if applied, err := st.Migrate(t.Context()); err != nil || applied != 1 {
		t.Fatalf("roll forward applied %d migrations, %v, want this one alone", applied, err)
	}
	want[5] = "legion-legion-legion-209-planner 4"
	if got := rowsAsText(t, st, stamps); !reflect.DeepEqual(got, want) {
		t.Fatalf("the roll forward stamped %v, want %v", got, want)
	}
}
