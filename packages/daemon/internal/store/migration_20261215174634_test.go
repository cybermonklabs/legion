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

// The migration leaves no stopped task. Each task a release before stopped is held where it
// stands for a failed claim, with no hold reason, which a person's todo or retry releases at the same
// place, and no task runs from it: LEGION-1's task stopped at step 2, its one task, and LEGION-4's,
// stopped at no act before its first step. An issue whose stopped task was the only work of its
// generation stands held from the phase its copy named, with the time of its hold; LEGION-2,
// whose stopped task stands beside a running task, keeps its phase and takes no hold, as the
// derivation of where an issue stands ranks a running task first; LEGION-3, a control with one
// running task, is untouched. The outbox loses each stop of a stopped task's step (op step_stop)
// and each notice and controller notice of kind task-stopped, and keeps every other row. The column
// stopped_reason is gone, and the state check refuses stopped. A second run applies nothing.
//
// Its way back gives back the schema of the release before, the column with its default and the
// check that admits stopped, and leaves the tasks it moved held, a state that release reads; the
// roll forward after it applies the migration again.
//
// The fault it catches is a stopped task left behind, a hold no copy shows, or a queued row the
// release no longer decodes (its control: the migration without its outbox delete, under which
// the step_stop and the task-stopped rows stand).
func TestTheStoppedTaskRemovedMigrationHoldsEachStoppedTaskWhereItStands(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const version = stoppedTaskRemovedVersion
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	before := schemaShape(t, st)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-1', 'LEGION-1', 'LEGION', 'stopped alone', 'implementing', 1, 'in_progress', 'A', 1),
			('LEGION-2', 'LEGION-2', 'LEGION', 'stopped beside a running task', 'implementing', 1, 'in_progress', 'B', 1),
			('LEGION-3', 'LEGION-3', 'LEGION', 'running', 'testing', 1, 'testing', 'C', 1),
			('LEGION-4', 'LEGION-4', 'LEGION', 'stopped before its first step', 'admitted', 1, 'todo', 'D', 1)`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			select key, 1, 1, 'owner', 'doc-' || lower(key), 'legion-legion-' || lower(key) || '-architect', now() from issues`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, stopped_reason, running_kind, position) values
			('LEGION-1', 1, 'a', 1, 'Build a.', 'stopped', 'task a of LEGION-1 was stopped by its owner', 'step', 2),
			('LEGION-2', 1, 'a', 1, 'Build a.', 'stopped', 'task a of LEGION-2 was stopped by its owner', 'step', 2),
			('LEGION-2', 1, 'b', 1, 'Build b.', 'running', '', 'step', 1),
			('LEGION-3', 1, 'a', 1, 'Build a.', 'running', '', 'step', 3),
			('LEGION-4', 1, 'a', 1, 'Build a.', 'stopped', 'task a of LEGION-4 was stopped by its owner', '', 0)`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
			('supervise', 'LEGION-1', '{"op":"step_stop","tree":"LEGION-1","role":"implementer","generation":1}', 0, now(), ''),
			('notice', 'LEGION-1', '{"kind":"task-stopped","role":"architect","stoppedBy":"legion-legion-legion-1-architect","reason":"task a of LEGION-1 was stopped by its owner"}', 0, now(), ''),
			('controller_notice', 'LEGION-1', '{"kind":"task-stopped","role":"architect"}', 0, now(), ''),
			('supervise', 'LEGION-3', '{"op":"start","tree":"LEGION-3","role":"tester","generation":1}', 0, now(), ''),
			('notice', 'LEGION-3', '{"kind":"held","role":"architect"}', 0, now(), '')`)
	const tasks = `select issue || ' ' || task || ' ' || state || ' ' || quote_literal(hold_reason) || ' ' ||
		quote_literal(running_kind) || ' ' || position::text from plan_tasks order by issue, task`
	const standing = `select key || ' ' || phase || ' ' || coalesce(held_from, '-') || ' ' || coalesce(hold_reason, '-') || ' ' ||
		exists (select 1 from issue_holds h where h.issue = issues.key)::text from issues order by key`
	const queued = `select kind || ' ' || issue || ' ' || coalesce(payload->>'op', payload->>'kind') from outbox order by id`
	if got, want := rowsAsText(t, st, standing), []string{
		"LEGION-1 implementing - - false", "LEGION-2 implementing - - false", "LEGION-3 testing - - false", "LEGION-4 admitted - - false",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the premise: the issues before the migration = %q, want %q", got, want)
	}

	if applied := migrateThrough(t, st, version); applied != 1 {
		t.Fatalf("the upgrade applied %d migrations, want 1", applied)
	}
	if got, want := rowsAsText(t, st, tasks), []string{
		"LEGION-1 a held '' 'step' 2",
		"LEGION-2 a held '' 'step' 2", "LEGION-2 b running '' 'step' 1",
		"LEGION-3 a running '' 'step' 3",
		"LEGION-4 a held '' '' 0",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("the tasks after the migration = %q, want %q: each stopped task held for a failed claim at its place, no task running from it", got, want)
	}
	if got, want := rowsAsText(t, st, standing), []string{
		"LEGION-1 held implementing - true", "LEGION-2 implementing - - false", "LEGION-3 testing - - false", "LEGION-4 held admitted - true",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("the issues after the migration = %q, want %q: held from its phase where no task of it runs, with the time of the hold", got, want)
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
	if got := rowsAsText(t, st, `select state || ' ' || quote_literal(stopped_reason) from plan_tasks where issue = 'LEGION-1'`); !reflect.DeepEqual(got, []string{"held ''"}) {
		t.Errorf("task a of LEGION-1 after the way back = %q, want held with no stop reason: the release before reads a held task", got)
	}
	if applied := migrateThrough(t, st, version); applied != 1 {
		t.Fatalf("the roll forward after the way back applied %d migrations, want 1", applied)
	}
}
