package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

const planTreeColumns = `select coalesce(string_agg(column_name, ',' order by column_name), '') from information_schema.columns
	where table_schema = current_schema() and table_name = 'plan_tasks'
	and (column_name in ('part_of', 'owner_role', 'parent_ref') or column_name like 'children\_wait\_%')`

const planTreeColumnsBefore = "children_wait_readmission,children_wait_reason,children_wait_start,children_wait_task,owner_role,parent_ref,part_of"

func TestThePlanTreeAndATasksHeldStartAreStoredInNoColumn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, stepRunsVersion-1)
	if got := rowsAsText(t, store, planTreeColumns); !reflect.DeepEqual(got, []string{planTreeColumnsBefore}) {
		t.Fatalf("the columns of the task tree and the held start before the migration = %v, want %s", got, planTreeColumnsBefore)
	}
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

	rollBackRunEpoch(t, store)
	for run := 1; run <= 2; run++ {
		execAll(t, store, wayBackOf(t, noRoundCountVersion, noRoundCountRelease), wayBackOf(t, signOffTimeVersion, signOffTimeRelease), wayBackOf(t, generationBoundsVersion, generationBoundsRelease),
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

	if applied, err := store.Migrate(ctx); err != nil || applied != 7 {
		t.Fatalf("the roll forward after the way back: applied %d migrations, %v; want seven", applied, err)
	}
	if got := rowsAsText(t, store, planTreeColumns); !reflect.DeepEqual(got, []string{""}) {
		t.Fatalf("plan_tasks after the roll forward holds %v, want no column of the task tree or of a task's held start", got)
	}
}
