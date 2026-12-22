package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

// checkStatesVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it; checkStatesRelease names the release it
// adds, as a failure to read its way back names it.
const (
	checkStatesVersion = 20261207134402
	checkStatesRelease = "the release that keeps the state of each check at each head"
)

// 20261207134402 creates the two tables of the check states, empty, and keeps every issue the
// release before recorded. The release before names neither table, and its insert of an issue
// still lands.
//
// The way back in the header, run as an operator runs it through psql (one exec, the simple
// protocol), drops the two tables and deletes the migration's own row, keeping every issue; the
// roll-forward's Migrate then applies the migration again, and only it, and the tables come back
// empty.
func TestTheCheckStatesMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, checkStatesVersion-1)
	exec := func(statement string) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("run %q: %v", statement, err)
		}
	}
	// The release before's insert of an issue.
	const releaseBeforesInsert = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values `
	exec(releaseBeforesInsert + `('ACME-1', 'ACME-1', 'ACME', 'root', 'testing', 1, 'in_progress', 'A', 3)`)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the check states: %v", err)
	}
	exec(releaseBeforesInsert + `('ACME-2', 'ACME-2', 'ACME', 'root', 'testing', 1, 'in_progress', 'B', 4)`)
	const tables = `select coalesce(to_regclass(name)::text, '') from unnest(array['check_states', 'check_state_sets'])
		with ordinality as listed(name, place) order by place`
	if got, want := rowsAsText(t, store, tables), []string{"check_states", "check_state_sets"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the tables after the migration = %v, want %v", got, want)
	}
	exec(`insert into check_states (issue, repo, head, check_id, state, dispatch_seq) values ('ACME-1', 'acme/widgets', 'h', 'k1', 'yes', 5)`)
	exec(`insert into check_state_sets (issue, repo, head, checks, dispatch_seq) values ('ACME-1', 'acme/widgets', 'h', '{k1}', 5)`)

	exec(wayBackOf(t, checkStatesVersion, checkStatesRelease))
	const left = `select row((select count(*) from issues), (select count(*) from schema_version where version = 20261207134402))::text`
	if got, want := rowsAsText(t, store, tables), []string{"", ""}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the tables after the way back = %v, want neither", got)
	}
	if got, want := rowsAsText(t, store, left), []string{"(2,0)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the way back (issues, the migration's row) = %v, want %v: both issues kept, the row gone", got, want)
	}

	applied, err := store.Migrate(ctx)
	if err != nil || applied != 1 {
		t.Fatalf("the roll-forward's migrate applied %d, %v; want the check states' migration alone", applied, err)
	}
	const held = `select row((select count(*) from check_states), (select count(*) from check_state_sets))::text`
	if got, want := rowsAsText(t, store, held), []string{"(0,0)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("(check_states, check_state_sets) after the roll-forward = %v, want %v: both tables empty", got, want)
	}
}
