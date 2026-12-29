package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

const (
	checkStatesVersion = 20261207134402
	checkStatesRelease = "the release that keeps the state of each check at each head"
)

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
	const releaseBeforesInsert = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values `
	exec(releaseBeforesInsert + `('ACME-1', 'ACME-1', 'ACME', 'root', 'testing', 1, 'in_progress', 'A', 3)`)
	if applied := migrateThrough(t, store, checkStatesVersion); applied != 1 {
		t.Fatalf("migrate through the check states applied %d migrations, want this one", applied)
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

	if applied := migrateThrough(t, store, checkStatesVersion); applied != 1 {
		t.Fatalf("the roll-forward applied %d migrations, want the check states' migration alone", applied)
	}
	const held = `select row((select count(*) from check_states), (select count(*) from check_state_sets))::text`
	if got, want := rowsAsText(t, store, held), []string{"(0,0)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("(check_states, check_state_sets) after the roll-forward = %v, want %v: both tables empty", got, want)
	}
}
