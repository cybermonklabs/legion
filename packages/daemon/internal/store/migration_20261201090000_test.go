package store

import (
	"context"
	"reflect"
	"testing"
)

// retroBesideMergeVersion is the version of the migration this file tests, so the test can
// migrate through everything before it whatever lands beside it.
const retroBesideMergeVersion = 20261201090000

// retroBesideMergeRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const retroBesideMergeRelease = "the release that runs the retro beside the merge"

// 20261201090000 adds run_retros.retro_beside_merge (record.RunRetro.RetroBesideMerge): false on
// every row the table holds, each a run that started before the release and walks the line it
// started on, and true on each row inserted after it that names no value, as a run's start writes
// its row (record.Postgres.MarkRunStarted). The negative control is the store before the
// migration, whose table holds no such column. Its way back, the last paragraph of the migration's
// header (migrations.WayBack), drops the column and deletes the migration's version row, so the
// roll-forward's Migrate applies the file again, which writes false on every row, the rows the
// release before inserted meanwhile among them.
func TestTheRunsBeforeTheRetroBesideTheMergeKeepTheirLineAndItsWayBackDropsTheMark(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, retroBesideMergeVersion-1)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	insertRun := func(issue string) {
		t.Helper()
		exec(`insert into run_retros (issue, generation, tree, started_at) values ($1, 1, $1, now())`, issue)
	}
	const column = `select count(*)::text from information_schema.columns where table_name = 'run_retros' and column_name = 'retro_beside_merge'`
	const marks = `select issue || ' ' || retro_beside_merge::text from run_retros order by issue`
	insertRun("LEGION-208")
	if got := rowsAsText(t, store, column); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the column before the migration = %v, want none", got)
	}

	migrateThrough(t, store, retroBesideMergeVersion)
	insertRun("LEGION-209")
	if got, want := rowsAsText(t, store, marks), []string{"LEGION-208 false", "LEGION-209 true"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the marks after the migration = %v, want %v: the run that started before it on its line, a run that starts after it beside the merge", got, want)
	}

	exec(wayBackOf(t, retroBesideMergeVersion, retroBesideMergeRelease))
	const version = `select count(*)::text from schema_version where version = 20261201090000`
	if got := rowsAsText(t, store, column+` union all `+version); !reflect.DeepEqual(got, []string{"0", "0"}) {
		t.Fatalf("the column and the version row after the way back = %v, want neither", got)
	}
	insertRun("LEGION-210")

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	if got, want := rowsAsText(t, store, marks), []string{"LEGION-208 false", "LEGION-209 false", "LEGION-210 false"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the marks after the roll-forward = %v, want %v: every run the table held then on the line it started on", got, want)
	}
}
