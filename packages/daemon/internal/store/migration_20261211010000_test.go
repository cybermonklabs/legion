package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

const launchedDefinitionVersion = 20261211010000
const launchedDefinitionRelease = "the release that records the plan-role definition a claim's process launched with"

// Existing claims and claims an earlier release inserts take no recorded definition or launch.
// Its upserts leave the columns alone, so a later generation must not trust that definition.
// The header's way back drops both columns and its version row, keeps the claims, runs twice,
// and re-arms the migration so roll-forward starts with no recorded definition on every claim.
func TestTheLaunchedDefinitionMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, launchedDefinitionVersion-1)
	const columns = `select count(*)::text from information_schema.columns where table_schema = current_schema()
		and table_name = 'claims' and column_name in ('launched_definition', 'launched_generation')`
	if got := rowsAsText(t, store, columns); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the launched-definition columns before the migration count %v, want none", got)
	}
	const earlierClaim = `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', 'LEGION-208', 'LEGION-208', 'implementer', $2, 'ses', '', 'idle', 0, 0, 0, 0)
		on conflict (token) do update set generation = excluded.generation`
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	const earlier = "legion-legion-legion-208-implementer"
	const later = "legion-legion-legion-209-implementer"
	exec(earlierClaim, earlier, 1)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the launched definition: %v", err)
	}
	for column, want := range map[string]string{
		"launched_definition": "text nullable=NO default=''::text",
		"launched_generation": "bigint nullable=NO default=0",
	} {
		if got := columnShape(t, store, "claims", column); got != want {
			t.Fatalf("claims.%s = %s, want %s", column, got, want)
		}
	}
	const definitions = `select token || ' [' || launched_definition || '] ' || launched_generation from claims order by token`
	if got, want := rowsAsText(t, store, definitions), []string{earlier + " [] 0"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("definitions after the migration = %v, want %v", got, want)
	}
	exec(earlierClaim, later, 1)
	exec(`update claims set launched_definition = 'definition-one', launched_generation = 1 where token = $1`, earlier)
	exec(earlierClaim, earlier, 2)
	if got, want := rowsAsText(t, store, definitions), []string{earlier + " [definition-one] 1", later + " [] 0"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("definitions after the earlier release's insert and upsert = %v, want %v", got, want)
	}

	block := wayBackOf(t, launchedDefinitionVersion, launchedDefinitionRelease)
	lines := strings.Split(block, "\n")
	if len(lines) < 2 || lines[0] != "begin;" || lines[len(lines)-1] != "commit;" {
		t.Fatalf("the way back must run in one transaction, got:\n%s", block)
	}
	for _, run := range []string{"first", "second"} {
		exec(block)
		if got := rowsAsText(t, store, columns); !reflect.DeepEqual(got, []string{"0"}) {
			t.Fatalf("the launched-definition columns after the %s way back count %v, want none", run, got)
		}
		if got := timesRecorded(t, store, launchedDefinitionVersion); got != 0 {
			t.Fatalf("version rows after the %s way back = %d, want none", run, got)
		}
		if got, want := rowsAsText(t, store, `select token || ' ' || generation from claims order by token`), []string{earlier + " 2", later + " 1"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("claims after the %s way back = %v, want %v", run, got, want)
		}
	}
	if applied, err := store.Migrate(ctx); err != nil || applied != 1 {
		t.Fatalf("roll-forward applied %d migrations, %v; want this one alone", applied, err)
	}
	if got, want := rowsAsText(t, store, definitions), []string{earlier + " [] 0", later + " [] 0"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("definitions after roll-forward = %v, want %v", got, want)
	}
}
