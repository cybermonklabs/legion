package store

import (
	"slices"
	"testing"
)

const retainedTasksColumnsVersion = 20261231160308

func TestTheRetainedTasksViewReadsEveryColumnOfPlanTasks(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	table := rowsAsText(t, st, `select column_name::text from information_schema.columns
		where table_schema = current_schema() and table_name = 'plan_tasks'`)
	progress := rowsAsText(t, st, `select a.attname::text from pg_attribute a join pg_type ty on ty.typrelid = a.attrelid
		where ty.typname = 'retained_progress' and ty.typnamespace = current_schema()::regnamespace and a.attnum > 0 and not a.attisdropped`)
	if !slices.Contains(table, "legacy_join_evidence") || len(progress) == 0 {
		t.Fatalf("the catalog lists plan_tasks as %q and retained_progress as %q: the comparison would not see the column the view lacked", table, progress)
	}
	want := slices.Sorted(slices.Values(slices.Concat(table, progress)))
	if got := rowsAsText(t, st, `select column_name::text from information_schema.columns
		where table_schema = current_schema() and table_name = 'retained_tasks' order by 1`); !slices.Equal(got, want) {
		t.Fatalf("the columns of retained_tasks = %q, want each column of plan_tasks and each field of its progress, %q", got, want)
	}

	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-208', 'LEGION-208', 'LEGION', 'Review the inputs', 'testing', 2, 'in_progress', 'A', 1)`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('LEGION-208', 2, 1, 'owner', 'plan', 'architect', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, legacy_join_evidence)
			values ('LEGION-208', 2, 'a', 1, 'Build the widget.', 'waiting', 'contradictory'),
			       ('LEGION-208', 2, 'b', 1, 'Test the widget.', 'waiting', '')`)
	if got := rowsAsText(t, st, `select task || ' ' || quote_literal(legacy_join_evidence) from retained_tasks
		where issue = 'LEGION-208' and generation = 2 order by task`); !slices.Equal(got, []string{"a 'contradictory'", "b ''"}) {
		t.Fatalf("the legacy join evidence that retained_tasks reads = %q, want each task's own", got)
	}
}
