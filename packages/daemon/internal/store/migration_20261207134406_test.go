package store

import (
	"context"
	"reflect"
	"testing"
)

// phaseReturnToVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it.
const phaseReturnToVersion = 20261207134406

// phaseReturnToRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const phaseReturnToRelease = "the release that keeps the step a tester's completion names until the check states decide"

// runTheTestingMoveWaysBack runs on conn, newest first, the ways back of the three migrations of
// the release whose testing move follows Dispatch's check states, each with its own version row:
// that of this migration, which drops phases.return_to and phases.failed_tasks, that of
// 20261207134405_phase_verdict_gone, which empties tester verdicts, reopens each tester whose
// completion stands while its issue is in testing and drops phases.states_serial, and that of
// 20261207134404_check_state_serials, which drops check_state_serials. A test that walks the ways
// back of every migration above an older one down to that one runs them first of all, before those
// of the check states
// (runTheCheckStatesWaysBack), since the ways back of a rollback run newest first.
func runTheTestingMoveWaysBack(t *testing.T, conn *wayBackConn) {
	t.Helper()
	for _, wayBack := range []struct {
		version int
		release string
	}{
		{phaseReturnToVersion, phaseReturnToRelease},
		{phaseVerdictGoneVersion, phaseVerdictGoneRelease},
		{checkStateSerialsVersion, checkStateSerialsRelease},
	} {
		if _, err := conn.run(t, wayBackOf(t, wayBack.version, wayBack.release), ""); err != nil {
			t.Fatalf("run the way back of %d: %v", wayBack.version, err)
		}
	}
}

// 20261207134406 adds phases.return_to, on the tester's row the step its completion names for its
// task to return to when the check states fail the testing step, at its default, 0, and
// phases.failed_tasks, the implementation inputs that completion names as failed, at its default,
// the empty array, on every row the migration finds; a write of a phase row that names neither
// still lands at those defaults, and failed_tasks refuses a null. Its way back, the last paragraph
// of the migration's header (migrations.WayBack), drops both columns and deletes the migration's
// version row, so the roll-forward's Migrate applies the file again, and only it, and adds the
// columns again at their defaults.
func TestThePhaseReturnToComesAtZeroAndItsWayBackLetsItComeAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, phaseReturnToVersion-1)
	exec := func(statement string) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('ACME-1', 'ACME-1', 'ACME', 'root', 'testing', 1, 'testing', 'A', 3)`)
	// A write of a phase row that names neither return_to nor failed_tasks.
	const insertNamingNoStep = `insert into phases (issue, role, claim, handoff_commit, handoff_record, handoff_version, rounds, verdict, states_serial, summary) values `
	exec(insertNamingNoStep + `('ACME-1', 'tester', 'tester-claim', 'head', 'test-1', 1, 0, '', 4, 'tested')`)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the phase's return_to: %v", err)
	}
	const kept = `select row(role, states_serial, return_to, failed_tasks)::text from phases order by role`
	if got, want := rowsAsText(t, store, kept), []string{"(tester,4,0,{})"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the phase rows after the migration (role, states_serial, return_to, failed_tasks) = %v, want %v: the row it found at 0 and none", got, want)
	}
	exec(insertNamingNoStep + `('ACME-1', 'reviewer', 'reviewer-claim', '', '', 0, 0, '', 0, '')`)
	if got, want := rowsAsText(t, store, kept), []string{"(reviewer,0,0,{})", "(tester,4,0,{})"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the phase rows after an insert naming neither column = %v, want %v: its row at 0 and none", got, want)
	}
	exec(`update phases set return_to = 2, failed_tasks = '{a}' where role = 'tester'`)
	if _, err := store.Pool().Exec(ctx, `update phases set return_to = -1 where role = 'reviewer'`); err == nil {
		t.Fatalf("return_to took -1, want the column's check to refuse a place below 0")
	}
	if _, err := store.Pool().Exec(ctx, `update phases set failed_tasks = null where role = 'reviewer'`); err == nil {
		t.Fatalf("failed_tasks took null, want the column to refuse it")
	}

	exec(wayBackOf(t, phaseReturnToVersion, phaseReturnToRelease))
	const columns = `select count(*)::text from information_schema.columns where table_schema = current_schema()
		and table_name = 'phases' and column_name in ('return_to', 'failed_tasks')`
	const version = `select count(*)::text from schema_version where version = 20261207134406`
	if got := append(rowsAsText(t, store, columns), rowsAsText(t, store, version)...); !reflect.DeepEqual(got, []string{"0", "0"}) {
		t.Fatalf("after the way back the columns and the version row = %v, want none", got)
	}
	applied, err := store.Migrate(ctx)
	if err != nil || applied != 1 {
		t.Fatalf("the roll-forward's migrate applied %d, %v; want the phase's return_to alone", applied, err)
	}
	if got, want := rowsAsText(t, store, kept), []string{"(reviewer,0,0,{})", "(tester,4,0,{})"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the phase rows after the roll-forward = %v, want %v: the columns again, at 0 and none on every row", got, want)
	}
}
