package store

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// taskHeldWordsVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it.
const taskHeldWordsVersion = 20261205042302

// taskHeldWordsRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const taskHeldWordsRelease = "the release that keeps the words behind a task's held start on the task's row"

// taskHeldWordsBelow is the write of task $1 of LEGION-208's plan at generation 1 in the columns of
// plan_tasks below this migration, holding the start of reviewing its issue's open children hold:
// an insert in the columns the release before's PutPlan names and no other, then the release
// before's write of the start (its record's SetHeldStart), which names no words.
var taskHeldWordsBelow = []string{
	`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, part_of, parent_ref,
	owner_role, merges, steps_by_default, state, stopped_reason, running_kind, position, pass, rounds, conflict_rounds, backward_moves, cap_told)
	values ('LEGION-208', 1, $1, 1, 'Build the gadget.', '{}', '', '', '', false, false, 'running', '', 'step', 2, 0, 0, 0, '{}', 0)`,
	`update plan_tasks set children_wait_start = 'reviewing', children_wait_task = 'Review it.', children_wait_reason = 'a child is open'
	where issue = 'LEGION-208' and generation = 1 and task = $1`,
}

// taskHeldWordsStands is where each task of LEGION-208 stands, as text in task id order, by the
// columns below this migration: its state, its place and the start its issue's children hold.
const taskHeldWordsStands = `select task || ' ' || state || ' at ' || running_kind || ' ' || position::text || ', holds ' ||
	quote_literal(children_wait_start) || ' ' || quote_literal(children_wait_task) || ' for ' || quote_literal(children_wait_reason)
	from plan_tasks where issue = 'LEGION-208' order by task`

// taskHeldWordsKept is the words each task of LEGION-208 keeps behind its held start's cause, as
// text in task id order, null for none.
const taskHeldWordsKept = `select task || ' ' || coalesce(children_wait_words::text, 'null') from plan_tasks where issue = 'LEGION-208' order by task`

// 20261205042302 keeps, on the row of a task whose start the open Dispatch children of its issue
// hold, the words of another author behind the cause of that start (plan_tasks.children_wait_words).
// The database is migrated through every version below this one, with a plan written by plain SQL
// in the columns those versions hold, task a holding the start of reviewing: children_wait_words is
// unknown before the migration, which is what shows the fixture is the shape below it. No release
// before this one kept a task's words, so each task the migration finds, holding a start or not,
// keeps where it stands and its start, and reads no words. A task written in the columns below the
// migration (the release before's PutPlan and SetHeldStart, which name no words) is still written
// after it, and reads none. The way back the migration's header gives, run after task a's start
// kept the words of a move back, drops the column and deletes the version row, leaves each task
// where it stood with its start, and the same write of a task lands after it. Migrate then adds the
// column again, with no words on any task. The way back runs again with no error, as each
// project's session of a rollback runs it: where the column is gone, and where plan_tasks is gone,
// which the way back of 20261117034837 drops.
//
// The fault it catches is a column added with no default, which refuses the release before's write
// of a task on a database the two releases share (its control: children_wait_words not null with
// no default, under which that write fails), and a way back that leaves the column standing or the
// version recorded.
func TestMigrationTaskHeldWords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, taskHeldWordsVersion-1)
	exec := func(sql string, args ...any) error {
		_, err := st.Pool().Exec(ctx, sql, args...)
		return err
	}
	writeBelow := func(task string) error {
		for _, statement := range taskHeldWordsBelow {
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
	if err := writeBelow("a"); err != nil {
		t.Fatalf("record task a of LEGION-208, holding a start, before the migration: %v", err)
	}
	if err := exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position)
		values ('LEGION-208', 1, 'b', 1, 'Build the widget.', 'running', 'step', 1)`); err != nil {
		t.Fatalf("record task b of LEGION-208 before the migration: %v", err)
	}
	if err := exec(`update plan_tasks set children_wait_words = null`); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a write of plan_tasks.children_wait_words before the migration = %v, want the column unknown: the fixture is not the old shape", err)
	}
	standsBefore := rowsAsText(t, st, taskHeldWordsStands)

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the words behind a task's held start: %v", err)
	}
	if got := rowsAsText(t, st, taskHeldWordsStands); !slices.Equal(got, standsBefore) {
		t.Fatalf("the tasks after the migration stand %v, want %v, where they stood", got, standsBefore)
	}
	if err := writeBelow("c"); err != nil {
		t.Fatalf("the write of task c in the columns below the migration, after it = %v, want it written: a write that names no words still lands", err)
	}
	noWords := []string{"a null", "b null", "c null"}
	if got := rowsAsText(t, st, taskHeldWordsKept); !slices.Equal(got, noWords) {
		t.Fatalf("the words after the migration are %v, want %v: no release before this one kept a task's words", got, noWords)
	}
	if err := exec(`update plan_tasks set children_wait_words = '{"text": "the tests miss the empty list", "by": "tester", "at": "2026-12-05T04:00:00Z"}'
		where task = 'a'`); err != nil {
		t.Fatalf("task a's start keeps the words of a move back: %v", err)
	}
	standsKept := rowsAsText(t, st, taskHeldWordsStands)

	wayBack := wayBackOf(t, taskHeldWordsVersion, taskHeldWordsRelease)
	for run := 1; run <= 2; run++ {
		if err := exec(wayBack); err != nil {
			t.Fatalf("run %d of the migration's way back: %v", run, err)
		}
	}
	if err := exec(`update plan_tasks set children_wait_words = null`); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a write of plan_tasks.children_wait_words after the way back = %v, want the column gone", err)
	}
	if got := rowsAsText(t, st, `select count(*)::text from schema_version where version = 20261205042302`); len(got) != 1 || got[0] != "0" {
		t.Fatalf("the version row after the way back = %v, want none", got)
	}
	if got := rowsAsText(t, st, taskHeldWordsStands); !slices.Equal(got, standsKept) {
		t.Fatalf("the tasks after the way back stand %v, want %v, where they stood with their starts", got, standsKept)
	}
	if err := writeBelow("d"); err != nil {
		t.Fatalf("the write of task d in the columns below the migration, after the way back = %v, want it written", err)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate again after the way back: %v", err)
	}
	if got, want := rowsAsText(t, st, taskHeldWordsKept), append(slices.Clone(noWords), "d null"); !slices.Equal(got, want) {
		t.Fatalf("the words after the roll forward are %v, want %v: the way back drops what the release before neither writes nor clears", got, want)
	}

	// The way back of 20261117034837 drops plan_tasks, and a project's session after the first
	// runs this way back again once the table is gone.
	if err := exec(wayBack); err != nil {
		t.Fatalf("run the way back to drop the column again: %v", err)
	}
	if err := exec(`drop table plan_tasks cascade`); err != nil {
		t.Fatalf("drop plan_tasks as the way back of 20261117034837 does: %v", err)
	}
	if err := exec(wayBack); err != nil {
		t.Fatalf("the way back once plan_tasks is gone: %v, want each statement to run with no error", err)
	}
}
