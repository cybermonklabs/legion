package store

import (
	"slices"
	"testing"
)

const planTaskSkipsMergeVersion = 20261222145533

func TestPlanTaskSkipsMergeMigrationKeepsLegacyMergeChoices(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, planTaskSkipsMergeVersion-1)
	execAll(t, st, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-208', 0, 1, 'owner', 'plan', 'owner', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, merges, state) values
			('LEGION-208', 0, 'a', 1, 'Build a.', false, 'waiting'),
			('LEGION-208', 0, 'b', 1, 'Build b.', true, 'waiting')`)

	const columns = `select column_name from information_schema.columns where table_schema = current_schema()
		and table_name = 'plan_tasks' and column_name = 'skips_merge'`
	if got := rowsAsText(t, st, columns); len(got) != 0 {
		t.Fatalf("the old schema already has %v: the fixture must precede the opt-out column", got)
	}
	applyVersion(t, st, planTaskSkipsMergeVersion)
	if got, want := rowsAsText(t, st, `select task || ' ' || merges || ' ' || skips_merge from plan_tasks order by task`),
		[]string{"a false false", "b true false"}; !slices.Equal(got, want) {
		t.Fatalf("upgraded rows (task, merges, skips_merge) = %v, want %v", got, want)
	}

	if err := runWayBack(t, st, wayBackOf(t, planTaskSkipsMergeVersion, "the release that records explicit merge opt-outs")); err != nil {
		t.Fatalf("roll back the opt-out column: %v", err)
	}
	if got := rowsAsText(t, st, columns); len(got) != 0 {
		t.Fatalf("rollback left columns %v, want no opt-out column", got)
	}
	if got, want := rowsAsText(t, st, `select task || ' ' || merges from plan_tasks order by task`),
		[]string{"a false", "b true"}; !slices.Equal(got, want) {
		t.Fatalf("rolled back rows (task, merges) = %v, want %v", got, want)
	}
}
