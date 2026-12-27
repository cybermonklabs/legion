package store

import (
	"context"
	"slices"
	"strings"
	"testing"
)

const waitedStartsVersion = 20261204000201

const waitedStartsRelease = "the release whose start after a wait for its agent is told what the start that waited would have been"

var waitedStartColumns = []string{"step_wait_from", "start_report", "start_task", "start_moved_back"}

var waitedStartsTaskBelow = []string{
	`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, part_of, parent_ref,
	owner_role, merges, steps_by_default, state, stopped_reason, running_kind, position, pass, rounds, conflict_rounds, backward_moves, cap_told)
	values ('LEGION-208', 1, $1, 1, 'Build the gadget.', '{}', '', '', '', false, false, 'running', '', 'step', 1, 0, 0, 0, '{}', 0)`,
	`update plan_tasks set step_wait = 'agent', step_wait_since = '2026-11-30 07:00:00+00' where issue = 'LEGION-208' and generation = 1 and task = $1`,
}

const waitedStartsStands = `select task || ' ' || state || ' at ' || running_kind || ' ' || position::text || ', pass ' || pass::text ||
	', waits for ' || quote_literal(step_wait) || ', started for ' || quote_literal(start_reason) from plan_tasks where issue = 'LEGION-208' order by task`

const waitedStartsKept = `select task || ' from ' || quote_literal(step_wait_from) || ', report ' || quote_literal(start_report) ||
	', task ' || quote_literal(start_task) || ', moved back ' || start_moved_back::text from plan_tasks where issue = 'LEGION-208' order by task`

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

	migrateThrough(t, st, stepRunsVersion-1)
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

	migrateThrough(t, st, stepRunsVersion-1)
	if got, want := rowsAsText(t, st, waitedStartsKept), append(slices.Clone(nothingKept), "e from '', report '', task '', moved back false"); !slices.Equal(got, want) {
		t.Fatalf("the starts after the roll forward kept %v, want %v: the way back drops what the release before neither writes nor clears", got, want)
	}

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
