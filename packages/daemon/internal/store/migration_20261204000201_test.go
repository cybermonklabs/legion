package store

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// waitedStartsVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it.
const waitedStartsVersion = 20261204000201

// waitedStartsRelease names the release whose way back the migration's header carries, as a failure
// to read that block names it.
const waitedStartsRelease = "the release whose start after a wait for its agent is told what the start that waited would have been"

// waitedStartColumns are the columns of plan_tasks 20261204000201 adds.
var waitedStartColumns = []string{"step_wait_from", "start_report", "start_task", "start_moved_back"}

// waitedStartsTaskBelow is the write of task $1 of LEGION-208's plan at generation 1 in the columns
// of plan_tasks below this migration: an insert in the columns the release before's PutPlan names
// and no other, then the wait of the task's step for its agent (record's SetStepWait), which
// 20261204000200_step_wait adds in this migration's own release.
var waitedStartsTaskBelow = []string{
	`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, part_of, parent_ref,
	owner_role, merges, steps_by_default, state, stopped_reason, running_kind, position, pass, rounds, conflict_rounds, backward_moves, cap_told)
	values ('LEGION-208', 1, $1, 1, 'Build the gadget.', '{}', '', '', '', false, false, 'running', '', 'step', 1, 0, 0, 0, '{}', 0)`,
	`update plan_tasks set step_wait = 'agent', step_wait_since = '2026-11-30 07:00:00+00' where issue = 'LEGION-208' and generation = 1 and task = $1`,
}

// waitedStartsStands is where each task of LEGION-208 stands, as text in task id order, by the
// columns below this migration: its state, its place, its pass, its step's wait and the reason its
// start kept.
const waitedStartsStands = `select task || ' ' || state || ' at ' || running_kind || ' ' || position::text || ', pass ' || pass::text ||
	', waits for ' || quote_literal(step_wait) || ', started for ' || quote_literal(start_reason) from plan_tasks where issue = 'LEGION-208' order by task`

// waitedStartsKept is what the start of each step of LEGION-208 kept for after its wait, as text in
// task id order: the phase its move left, its report, its task as written and whether it moved back.
const waitedStartsKept = `select task || ' from ' || quote_literal(step_wait_from) || ', report ' || quote_literal(start_report) ||
	', task ' || quote_literal(start_task) || ', moved back ' || start_moved_back::text from plan_tasks where issue = 'LEGION-208' order by task`

// 20261204000201 keeps, on the row of a task whose step waits for its agent, what the start that
// found it waiting would have raised and told, so the start after the wait is that start: the phase
// its move left (step_wait_from), what it tells of the step before and the pull request
// (start_report), a task it tells as written (start_task) and whether its move was a move back
// (start_moved_back). The database is migrated through every version below this one, the newest of
// them 20261204000200_step_wait, which ships in this migration's own release, with a plan written
// by plain SQL in the columns those versions hold, task a's step waiting for its agent:
// step_wait_from is unknown before the migration, which is what shows the fixture is the shape
// below it. No start kept anything before this migration, so each task the migration finds,
// waiting or not, keeps where it stands and its wait, and reads no phase, no report, no task and no
// move back. A task written in the columns below the migration (the release before's PutPlan, which
// names none of the four columns, then a step wait) is still written after it, and reads the same.
// The way back the migration's header gives, run alone after task a's start kept what a move back
// out of testing tells, drops the four columns and deletes the version row, leaves each task where
// it stood with its wait, and the same write of a task lands after it. Migrate then adds the
// columns again, with nothing kept on any task. The way back runs again with no error, as each
// project's session of a rollback runs it: where the columns are gone, and where plan_tasks is
// gone, which the way back of 20261117034837 drops. A rollback of the release also runs the way
// back of 20261204000200_step_wait, which drops the wait this test leaves standing, in the order of
// docs/rollbacks/README.md#rollback-order (TestARollbackAndItsRollForwardKeepEveryRecordOfTheWalk,
// internal/daemon, runs the two).
//
// The fault it catches is a column added with no default, which refuses the release before's write
// of a task on a database the two releases share (its control: start_report not null with no
// default, under which that write fails), and a way back that leaves a column standing.
func TestMigrationWaitedStarts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, waitedStartsVersion-1)
	exec := func(sql string, args ...any) error {
		_, err := st.Pool().Exec(ctx, sql, args...)
		return err
	}
	writeBelow := func(task string) error {
		for _, statement := range waitedStartsTaskBelow {
			if err := exec(statement, task); err != nil {
				return err
			}
		}
		return nil
	}
	if err := exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-208', 1, 1, 'owner', 'artifact', 'legion-legion-legion-208-architect', now())`); err != nil {
		t.Fatalf("record the plan of LEGION-208 before the migration: %v", err)
	}
	for _, task := range []struct {
		id, state string
		position  int
	}{
		{"a", "running", 1},
		{"b", "running", 2},
		{"c", "stopped", 1},
	} {
		if err := exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position, pass)
			values ('LEGION-208', 1, $1, 1, 'Build the widget.', $2, 'step', $3, 2)`, task.id, task.state, task.position); err != nil {
			t.Fatalf("record task %s of LEGION-208 before the migration: %v", task.id, err)
		}
	}
	if err := exec(`update plan_tasks set step_wait = 'agent', step_wait_since = '2026-11-30 06:00:00+00',
		start_reason = 'the reviewer sent the work back' where issue = 'LEGION-208' and task = 'a'`); err != nil {
		t.Fatalf("task a's step waits for its agent before the migration: %v", err)
	}
	for _, column := range waitedStartColumns {
		if err := exec(`update plan_tasks set ` + column + ` = default`); err == nil || !strings.Contains(err.Error(), "does not exist") {
			t.Fatalf("a write of plan_tasks.%s before the migration = %v, want the column unknown: the fixture is not the old shape", column, err)
		}
	}
	standsBefore := rowsAsText(t, st, waitedStartsStands)

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate through what a waited start keeps: %v", err)
	}
	if got := rowsAsText(t, st, waitedStartsStands); !slices.Equal(got, standsBefore) {
		t.Fatalf("the tasks after the migration stand %v, want %v, where they stood", got, standsBefore)
	}
	if err := writeBelow("d"); err != nil {
		t.Fatalf("the write of task d in the columns below the migration, after it = %v, want it written: a write that names none of the four columns still lands", err)
	}
	nothingKept := []string{
		"a from '', report '', task '', moved back false",
		"b from '', report '', task '', moved back false",
		"c from '', report '', task '', moved back false",
		"d from '', report '', task '', moved back false",
	}
	if got := rowsAsText(t, st, waitedStartsKept); !slices.Equal(got, nothingKept) {
		t.Fatalf("the starts after the migration kept %v, want %v: no release before this one kept a start", got, nothingKept)
	}
	if err := exec(`update plan_tasks set step_wait_from = 'testing', start_report = ' Tester''s verdict: fail. Pull request: #42.',
		start_task = '', start_moved_back = true where task = 'a'`); err != nil {
		t.Fatalf("task a's start keeps what a move back out of testing tells: %v", err)
	}
	standsKept := rowsAsText(t, st, waitedStartsStands)

	wayBack := wayBackOf(t, waitedStartsVersion, waitedStartsRelease)
	for run := 1; run <= 2; run++ {
		if err := exec(wayBack); err != nil {
			t.Fatalf("run %d of the migration's way back: %v", run, err)
		}
	}
	for _, column := range waitedStartColumns {
		if err := exec(`update plan_tasks set ` + column + ` = default`); err == nil || !strings.Contains(err.Error(), "does not exist") {
			t.Fatalf("a write of plan_tasks.%s after the way back = %v, want the column gone", column, err)
		}
	}
	if got := rowsAsText(t, st, `select count(*)::text from schema_version where version = 20261204000201`); len(got) != 1 || got[0] != "0" {
		t.Fatalf("the version row after the way back = %v, want none", got)
	}
	if got := rowsAsText(t, st, waitedStartsStands); !slices.Equal(got, standsKept) {
		t.Fatalf("the tasks after the way back stand %v, want %v, where they stood with their waits", got, standsKept)
	}
	if err := writeBelow("e"); err != nil {
		t.Fatalf("the write of task e in the columns below the migration, after the way back = %v, want it written", err)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate again after the way back: %v", err)
	}
	if got, want := rowsAsText(t, st, waitedStartsKept), append(slices.Clone(nothingKept), "e from '', report '', task '', moved back false"); !slices.Equal(got, want) {
		t.Fatalf("the starts after the roll forward kept %v, want %v: the way back drops what the release before neither writes nor clears", got, want)
	}

	// The way back of 20261117034837 drops plan_tasks, and a project's session after the first
	// runs this way back again once the table is gone.
	if err := exec(wayBack); err != nil {
		t.Fatalf("run the way back to drop the columns again: %v", err)
	}
	if err := exec(`drop table plan_tasks cascade`); err != nil {
		t.Fatalf("drop plan_tasks as the way back of 20261117034837 does: %v", err)
	}
	if err := exec(wayBack); err != nil {
		t.Fatalf("the way back once plan_tasks is gone: %v, want each statement to run with no error", err)
	}
}
