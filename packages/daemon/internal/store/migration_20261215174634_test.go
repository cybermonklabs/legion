package store

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// stoppedTaskRemovedVersion is the version of 20261215174634_stopped_task_removed.up.sql.
const stoppedTaskRemovedVersion = 20261215174634

// stopHoldsNothingVersion is the version of 20261214120600_stopped_task_holds_nothing.up.sql, the
// last migration before which a stopped task held its issue (hold_reason task-stopped).
const stopHoldsNothingVersion = 20261214120600

// The migration leaves no stopped task, and records each one it clears for the daemon's first boot,
// which moves its issue to backlog (workflow's Engine.BacklogStoppedTasks): a stop was a person's
// or an owner's decision, and backlog is its form in this release. The rows are seeded as the
// release that held a stopped task's issue wrote them (below 20261214120600), and the upgrade runs
// every migration from there. LEGION-1, held task-stopped from implementing with the time of its
// hold, its one task stopped at step 2; LEGION-2, a task stopped at step 2 beside a running one;
// LEGION-4, a task stopped at no act before its first step; LEGION-5, a task stopped in its run
// before the current one; LEGION-3, a control with one running task. After the upgrade no issue is
// held for a stop, no task is stopped, and the state check refuses stopped: each task of an
// issue's current run that was stopped stands back where it stood, running at its step or waiting
// at no act, and is recorded in stopped_task_backlogs with its issue and generation; LEGION-5's
// task of the earlier run is left, and recorded nowhere, since its run is over. The outbox loses
// each stop of a step (op step_stop) and each notice of kind task-stopped, and keeps every other
// row. The column stopped_reason is gone. A second run applies nothing.
//
// Its way back gives back the schema of the release before: the column with its default, the check
// that admits stopped, no stopped_task_backlogs. Each task it recorded is stopped again, a state that
// release reads, so the roll forward after it records the same tasks again.
//
// The fault it catches is a stopped task that comes through the upgrade with nothing to send its
// issue to backlog (its control: the migration without its record of the stopped tasks, under which
// stopped_task_backlogs holds no row), a stopped task left behind, or a queued row this release no
// longer decodes.
func TestTheStoppedTaskRemovedMigrationRecordsEachStoppedTaskForTheBootsBacklog(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const version = stoppedTaskRemovedVersion
	st := emptyStore(t)
	migrateThrough(t, st, stopHoldsNothingVersion-1)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, held_from, hold_reason, generation, status, rank, last_dispatch_seq) values
			('LEGION-1', 'LEGION-1', 'LEGION', 'held for its stopped task', 'held', 'implementing', 'task-stopped', 1, 'in_progress', 'A', 1),
			('LEGION-2', 'LEGION-2', 'LEGION', 'stopped beside a running task', 'implementing', null, null, 1, 'in_progress', 'B', 1),
			('LEGION-3', 'LEGION-3', 'LEGION', 'running', 'testing', null, null, 1, 'testing', 'C', 1),
			('LEGION-4', 'LEGION-4', 'LEGION', 'stopped before its first step', 'admitted', null, null, 1, 'todo', 'D', 1),
			('LEGION-5', 'LEGION-5', 'LEGION', 'stopped in its run before', 'implementing', null, null, 2, 'in_progress', 'E', 1)`,
		`insert into issue_holds (issue, held_at) values ('LEGION-1', now())`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			select key, generation, 1, 'owner', 'doc-' || lower(key), 'legion-legion-' || lower(key) || '-architect', now() from issues
			union all select 'LEGION-5', 1, 1, 'owner', 'doc-legion-5', 'legion-legion-legion-5-architect', now()`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, stopped_reason, running_kind, position) values
			('LEGION-1', 1, 'a', 1, 'Build a.', 'stopped', 'task a of LEGION-1 was stopped by its owner', 'step', 2),
			('LEGION-2', 1, 'a', 1, 'Build a.', 'stopped', 'task a of LEGION-2 was stopped by its owner', 'step', 2),
			('LEGION-2', 1, 'b', 1, 'Build b.', 'running', '', 'step', 1),
			('LEGION-3', 1, 'a', 1, 'Build a.', 'running', '', 'step', 3),
			('LEGION-4', 1, 'a', 1, 'Build a.', 'stopped', 'task a of LEGION-4 was stopped by its owner', '', 0),
			('LEGION-5', 1, 'a', 1, 'Build a.', 'stopped', 'task a of LEGION-5 was stopped by its owner', 'step', 1),
			('LEGION-5', 2, 'a', 1, 'Build a.', 'running', '', 'step', 1)`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
			('supervise', 'LEGION-1', '{"op":"step_stop","tree":"LEGION-1","role":"implementer","generation":1}', 0, now(), ''),
			('notice', 'LEGION-1', '{"kind":"task-stopped","role":"architect","stoppedBy":"legion-legion-legion-1-architect","reason":"task a of LEGION-1 was stopped by its owner"}', 0, now(), ''),
			('controller_notice', 'LEGION-1', '{"kind":"task-stopped","role":"architect"}', 0, now(), ''),
			('supervise', 'LEGION-3', '{"op":"start","tree":"LEGION-3","role":"tester","generation":1}', 0, now(), ''),
			('notice', 'LEGION-3', '{"kind":"held","role":"architect"}', 0, now(), '')`)
	migrateThrough(t, st, version-1)
	before := schemaShape(t, st)
	const tasks = `select issue || ' ' || generation::text || ' ' || task || ' ' || state || ' ' || quote_literal(hold_reason) || ' ' ||
		quote_literal(running_kind) || ' ' || position::text from plan_tasks order by issue, generation, task`
	const standing = `select key || ' ' || phase || ' ' || coalesce(held_from, '-') || ' ' || coalesce(hold_reason, '-') || ' ' ||
		exists (select 1 from issue_holds h where h.issue = issues.key)::text from issues order by key`
	const queued = `select kind || ' ' || issue || ' ' || coalesce(payload->>'op', payload->>'kind') from outbox order by id`
	const recorded = `select issue || ' ' || generation::text || ' ' || task from stopped_task_backlogs order by issue, generation, task`
	if got, want := rowsAsText(t, st, standing)[0], "LEGION-1 implementing - - false"; got != want {
		t.Fatalf("the premise: LEGION-1 below this migration = %q, want %q, the hold 20261214120600 took away", got, want)
	}

	if applied := migrateThrough(t, st, version); applied != 1 {
		t.Fatalf("the upgrade applied %d migrations, want 1", applied)
	}
	if got, want := rowsAsText(t, st, tasks), []string{
		"LEGION-1 1 a running '' 'step' 2",
		"LEGION-2 1 a running '' 'step' 2", "LEGION-2 1 b running '' 'step' 1",
		"LEGION-3 1 a running '' 'step' 3",
		"LEGION-4 1 a waiting '' '' 0",
		"LEGION-5 1 a left '' 'step' 1", "LEGION-5 2 a running '' 'step' 1",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("the tasks after the migration = %q, want %q: each stopped task of an issue's run back where it stood, and an earlier run's left", got, want)
	}
	if got, want := rowsAsText(t, st, recorded), []string{"LEGION-1 1 a", "LEGION-2 1 a", "LEGION-4 1 a"}; !reflect.DeepEqual(got, want) {
		t.Errorf("stopped_task_backlogs after the migration = %q, want %q: each stopped task of an issue's current run, for the boot's backlog", got, want)
	}
	if got, want := rowsAsText(t, st, standing), []string{
		"LEGION-1 implementing - - false", "LEGION-2 implementing - - false", "LEGION-3 testing - - false",
		"LEGION-4 admitted - - false", "LEGION-5 implementing - - false",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("the issues after the migration = %q, want %q: no issue held for a stop", got, want)
	}
	if got, want := rowsAsText(t, st, queued), []string{"supervise LEGION-3 start", "notice LEGION-3 held"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the outbox after the migration = %q, want %q: no step_stop and no task-stopped notice, every other row kept", got, want)
	}
	const column = `select count(*)::text from information_schema.columns
		where table_schema = current_schema() and table_name = 'plan_tasks' and column_name = 'stopped_reason'`
	if got := rowsAsText(t, st, column); !reflect.DeepEqual(got, []string{"0"}) {
		t.Errorf("plan_tasks.stopped_reason after the migration counts %q columns, want none", got)
	}
	if _, err := st.Pool().Exec(ctx, `update plan_tasks set state = 'stopped' where issue = 'LEGION-3'`); err == nil ||
		!strings.Contains(err.Error(), "plan_tasks_state_check") {
		t.Errorf("a write of the state stopped after the migration = %v, want it refused by plan_tasks_state_check", err)
	}
	if applied := migrateThrough(t, st, version); applied != 0 {
		t.Fatalf("a second upgrade applied %d migrations, want 0", applied)
	}

	block, err := migrations.WayBack(version)
	if err != nil {
		t.Fatalf("the way back of %d: %v, want the block its header carries", version, err)
	}
	if err := runWayBack(t, st, block); err != nil {
		t.Fatalf("run the way back of %d: %v", version, err)
	}
	if extra, missing := shapeDiff(schemaShape(t, st), before); len(extra)+len(missing) != 0 {
		t.Errorf("after the way back the schema holds %q the release before's does not, and lacks %q", extra, missing)
	}
	if got, want := rowsAsText(t, st, `select issue || ' ' || generation::text || ' ' || task || ' ' || state from plan_tasks
		where state in ('stopped', 'left') order by issue, generation, task`), []string{
		"LEGION-1 1 a stopped", "LEGION-2 1 a stopped", "LEGION-4 1 a stopped", "LEGION-5 1 a left",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("the stopped and left tasks after the way back = %q, want %q: each task the migration recorded stopped again", got, want)
	}
	if applied := migrateThrough(t, st, version); applied != 1 {
		t.Fatalf("the roll forward after the way back applied %d migrations, want 1", applied)
	}
	if got, want := rowsAsText(t, st, recorded), []string{"LEGION-1 1 a", "LEGION-2 1 a", "LEGION-4 1 a"}; !reflect.DeepEqual(got, want) {
		t.Errorf("stopped_task_backlogs after the roll forward = %q, want %q", got, want)
	}
}
