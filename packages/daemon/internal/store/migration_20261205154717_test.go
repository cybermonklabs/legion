package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

// claimStartingSinceVersion is the version of the migration this file tests, so the test can
// migrate through everything before it whatever lands beside it.
const claimStartingSinceVersion = 20261205154717

// claimStartingSinceRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const claimStartingSinceRelease = "the release that records when a claim's start began"

// 20261205154717 adds claims.starting_since, when a claim moved into a state of a start under way
// that has not reached its agent's ready. Every claim the release before left holds none, a claim
// starting at the upgrade among them: the upgrade knows no moment that start began. The way back,
// the last paragraph of the migration's header (migrations.WayBack), is one transaction that drops
// the column and deletes the version row, keeps every claim, and runs a second time with no error
// over the store the first run left; the roll forward then applies the migration again, alone, and
// adds the column again, null on every claim, which the times the column held before the way back
// do not outlive.
func TestTheClaimsStartingTimeComesNullAndItsWayBackTakesItOff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, claimStartingSinceVersion-1)
	exec := func(statement string) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const column = `select count(*)::text from information_schema.columns where table_schema = current_schema()
		and table_name = 'claims' and column_name = 'starting_since'`
	if got := rowsAsText(t, store, column); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the columns starting_since of claims before the migration count %v, want none: the fixture is not the old shape", got)
	}
	// The release before's write of a claim names each column it writes, and starting_since is none
	// of them: an architect launching at the upgrade.
	exec(`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ('legion-legion-legion-208-architect', 'legion', 'LEGION-208', 'LEGION-208', 'architect', 1, '', '', 'launching', 0, 0, 0, 0)`)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the claim's starting time: %v", err)
	}
	const claims = `select token || ' ' || state || ' ' || coalesce(starting_since::text, 'none') from claims`
	want := []string{"legion-legion-legion-208-architect launching none"}
	if got := rowsAsText(t, store, claims); !reflect.DeepEqual(got, want) {
		t.Fatalf("the claims after the migration = %v, want %v: the upgrade knows no moment the claim's start began", got, want)
	}
	// A time as this release's write of the claim leaves it, which the way back takes with the column.
	exec(`update claims set starting_since = now()`)

	block := wayBackOf(t, claimStartingSinceVersion, claimStartingSinceRelease)
	if lines := strings.Split(block, "\n"); len(lines) < 2 || lines[0] != "begin;" || lines[len(lines)-1] != "commit;" {
		t.Fatalf("the way back of %s opens with %q and closes with %q, want begin; and commit;: its statements must run as one transaction",
			claimStartingSinceRelease, lines[0], lines[len(lines)-1])
	}
	const gone = `select count(*)::text from information_schema.columns where table_schema = current_schema()
		and table_name = 'claims' and column_name = 'starting_since'
		union all select count(*)::text from schema_version where version = 20261205154717
		union all select token || ' ' || state from claims`
	for _, run := range []string{"first", "second"} {
		if _, err := store.Pool().Exec(ctx, block); err != nil {
			t.Fatalf("the %s run of the way back: %v", run, err)
		}
		if got, want := rowsAsText(t, store, gone), []string{"0", "0", "legion-legion-legion-208-architect launching"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the column, the version row and the claims after the %s run of the way back = %v, want %v", run, got, want)
		}
	}

	applied, err := store.Migrate(ctx)
	if err != nil {
		t.Fatalf("roll forward: %v", err)
	}
	if applied != 1 {
		t.Fatalf("the roll forward applied %d migrations, want this one alone, again", applied)
	}
	if got := rowsAsText(t, store, claims); !reflect.DeepEqual(got, want) {
		t.Fatalf("the claims after the roll forward = %v, want %v: the column added again, null", got, want)
	}
}
