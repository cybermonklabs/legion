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

// The upgrade stamps every claim that has started a process — one with a row of claim_launches —
// with its issue's current run for its role: a tree root's architect the tree's run, every other
// claim its issue's generation, so each reads as a restart. A claim that never started a process
// keeps 0, and so does one whose issue the record does not hold. The way back drops the column,
// twice over, and an earlier writer goes on; the roll forward stamps the claims again.
//
// Negative controls: a backfill that reads the issue's generation for the tree root's architect
// fails the architect's row; one that stamps every claim of a recorded issue fails the planner's.
func TestTheClaimProcessRunUpgradeStampsEveryClaimThatRanAndItsWayBackDropsIt(t *testing.T) {
	t.Parallel()
	const version = 20261212100326
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, tree_generation, status, rank, last_dispatch_seq) values
		('LEGION-208', 'LEGION-208', 'legion', 'a root whose next change raised its generation', 'implementing', 5, 3, 'in_progress', '000208', 0),
		('LEGION-209', 'LEGION-208', 'legion', 'a child', 'implementing', 4, 4, 'in_progress', '000209', 0)`,
		`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
		('legion-legion-legion-208-architect', 'legion', 'LEGION-208', 'LEGION-208', 'architect', 2, '', '', 'working', 0, 0, 0, 0),
		('legion-legion-legion-208-implementer', 'legion', 'LEGION-208', 'LEGION-208', 'implementer', 1, '', '', 'suspended', 0, 0, 0, 0),
		('legion-legion-legion-209-architect', 'legion', 'LEGION-208', 'LEGION-209', 'architect', 1, '', '', 'idle', 0, 0, 0, 0),
		('legion-legion-legion-209-planner', 'legion', 'LEGION-208', 'LEGION-209', 'planner', 0, '', '', 'queued', 0, 0, 0, 0),
		('legion-legion-legion-210-tester', 'legion', 'LEGION-210', 'LEGION-210', 'tester', 1, '', '', 'suspended', 0, 0, 0, 0)`,
		`insert into claim_launches (claim, generation) values
		('legion-legion-legion-208-architect', 1), ('legion-legion-legion-208-architect', 2),
		('legion-legion-legion-208-implementer', 1), ('legion-legion-legion-209-architect', 1),
		('legion-legion-legion-210-tester', 1)`)
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	const stamps = `select token || ' ' || process_run from claims order by token`
	want := []string{
		"legion-legion-legion-208-architect 3",   // the tree's run
		"legion-legion-legion-208-implementer 5", // the root's own generation
		"legion-legion-legion-209-architect 4",   // a child's own architect: the child's generation
		"legion-legion-legion-209-planner 0",     // never started a process
		"legion-legion-legion-210-tester 0",      // an issue the record does not hold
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
	// An earlier writer goes on after the way back, and its claims start processes the upgrade
	// reads again on the roll forward.
	execAll(t, st, `update claims set generation = 1, state = 'launching' where token = 'legion-legion-legion-209-planner'`,
		`insert into claim_launches (claim, generation) values ('legion-legion-legion-209-planner', 1)`)
	if applied, err := st.Migrate(t.Context()); err != nil || applied != 1 {
		t.Fatalf("roll forward applied %d migrations, %v, want this one alone", applied, err)
	}
	want[3] = "legion-legion-legion-209-planner 4"
	if got := rowsAsText(t, st, stamps); !reflect.DeepEqual(got, want) {
		t.Fatalf("the roll forward stamped %v, want %v", got, want)
	}
}
