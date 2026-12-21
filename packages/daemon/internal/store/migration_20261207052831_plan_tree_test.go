package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

// planTreeColumns is each column of plan_tasks that holds a copy of the plan's task tree or a
// start held on a task, which 20261207052831_step_runs drops: the part, the owner's role and the
// `parent` of a task's block, and the four columns of a task's held start. It reads
// information_schema, so a later migration that adds one of them back under any type is read too.
const planTreeColumns = `select coalesce(string_agg(column_name, ',' order by column_name), '') from information_schema.columns
	where table_schema = current_schema() and table_name = 'plan_tasks'
	and (column_name in ('part_of', 'owner_role', 'parent_ref') or column_name like 'children\_wait\_%')`

// planTreeColumnsBefore is what planTreeColumns reads where every one of them stands: on the store
// of the release before 20261207052831, and after its way back.
const planTreeColumnsBefore = "children_wait_readmission,children_wait_reason,children_wait_start,children_wait_task,owner_role,parent_ref,part_of"

// 20261207052831 keeps no copy of the plan's task tree and no start held on a task: after every
// migration plan_tasks has no column part_of, owner_role, parent_ref or children_wait_*, since the
// plan document is the one source of a task's part, parent and owner (register_plan reads it before
// a later version's fact, intake.PlanGiven.Held) and every start open children hold is kept on the
// issue (issues.children_wait_start). A task that holds a start of its own stops the migration,
// naming it, and nothing is dropped; once the start is cleared the migration runs. The way back,
// run after 20261215102522_plan_run_generation_bounds' and 20261210084214_legacy_reviewer_runs' as
// a rollback runs the ways back newest first, adds the columns again, empty on every task, with the
// checks 20261204000100_task_held wrote, and runs again with no error; the roll forward drops them
// again.
//
// The check that fails where a stored copy comes back is planTreeColumns read after the
// migrations: it must read none. Its control is the way back, which adds the seven columns again:
// the same read then answers every one of them, so a migration that kept or added back any of them
// fails that read after the migrations, naming the column. The faults it catches beside it are a
// migration that drops a task's held start it holds (its control: the migration without its
// refusal, under which the task's start of reviewing is dropped with its column), and a way back
// that leaves a column out or its check (its controls: the way back without one of its adds, under
// which planTreeColumns read after the way back lacks that column and the read of the issue's task
// names a column plan_tasks does not hold, and the way back without the checks, under which a task
// beside no start takes a task text).
func TestThePlanTreeAndATasksHeldStartAreStoredInNoColumn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, stepRunsVersion-1)
	if got := rowsAsText(t, store, planTreeColumns); !reflect.DeepEqual(got, []string{planTreeColumnsBefore}) {
		t.Fatalf("the columns of the task tree and the held start before the migration = %v, want %s", got, planTreeColumnsBefore)
	}
	// The issue's task a holds a start of its own, as a release before wrote one on a task of a plan
	// of several, with a parent its block named.
	execAll(t, store,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'reviewing', 1, 'in_progress', 'A', 1)`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('LEGION-208', 1, 1, 'owner', 'doc-LEGION-208', 'legion-legion-legion-208-architect', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position, parent_ref,
			children_wait_start, children_wait_task, children_wait_reason)
			values ('LEGION-208', 1, 'a', 1, 'Build the widget.', 'running', 'step', 2, 'dispatch://ACME-1/spec#b-r1',
			'reviewing', 'Review the widget.', 'a child is open')`)

	if _, err := store.Migrate(ctx); err == nil || !strings.Contains(err.Error(), "task a of LEGION-208 at generation 1 holds the start of reviewing") {
		t.Fatalf("the migration over a task that holds a start of its own = %v, want it refused naming task a of LEGION-208", err)
	}
	if got := rowsAsText(t, store, `select children_wait_start from plan_tasks where issue = 'LEGION-208'`); !reflect.DeepEqual(got, []string{"reviewing"}) {
		t.Fatalf("LEGION-208's task after the refused migration holds the start %v, want reviewing, as it stood", got)
	}
	if got := timesRecorded(t, store, stepRunsVersion); got != 0 {
		t.Fatalf("the version rows of the refused migration = %d, want none", got)
	}

	execAll(t, store, `update plan_tasks set children_wait_start = '', children_wait_task = '', children_wait_reason = '' where issue = 'LEGION-208'`)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("the migration once no task holds a start: %v", err)
	}
	if got := rowsAsText(t, store, planTreeColumns); !reflect.DeepEqual(got, []string{""}) {
		t.Fatalf("plan_tasks after the migrations holds %v, want no column of the task tree or of a task's held start", got)
	}

	for run := 1; run <= 2; run++ {
		execAll(t, store, wayBackOf(t, noLingerVersion, noLingerRelease), wayBackOf(t, childrenHoldsVersion, childrenHoldsRelease), wayBackOf(t, noRoundCountVersion, noRoundCountRelease),
			wayBackOf(t, signOffTimeVersion, signOffTimeRelease), wayBackOf(t, generationBoundsVersion, generationBoundsRelease),
			wayBackOf(t, legacyReviewerRunsVersion, legacyReviewerRunsRelease), wayBackOf(t, stepRunsVersion, stepRunsRelease))
	}
	if got := rowsAsText(t, store, planTreeColumns); !reflect.DeepEqual(got, []string{planTreeColumnsBefore}) {
		t.Fatalf("the columns of the task tree and the held start after the way back = %v, want %s again", got, planTreeColumnsBefore)
	}
	if got := rowsAsText(t, store, `select concat_ws('|', task, quote_literal(part_of), quote_literal(owner_role), quote_literal(parent_ref),
		quote_literal(children_wait_start), quote_literal(children_wait_task), quote_literal(children_wait_reason),
		coalesce(children_wait_readmission::text, 'null')) from plan_tasks where issue = 'LEGION-208'`); !reflect.DeepEqual(got,
		[]string{"a|''|''|''|''|''|''|null"}) {
		t.Fatalf("LEGION-208's task after the way back = %v, want every column empty, as the release before writes a task that holds no start", got)
	}
	if _, err := store.Pool().Exec(ctx, `update plan_tasks set children_wait_task = 'Review the widget.' where issue = 'LEGION-208'`); !refusedBy(err, "23514", "plan_tasks_children_wait_task_check") {
		t.Fatalf("a task text beside no start after the way back = %v, want plan_tasks_children_wait_task_check to refuse it (23514)", err)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("the roll forward after the way back: %v", err)
	}
	if got := rowsAsText(t, store, planTreeColumns); !reflect.DeepEqual(got, []string{""}) {
		t.Fatalf("plan_tasks after the roll forward holds %v, want no column of the task tree or of a task's held start", got)
	}
}
