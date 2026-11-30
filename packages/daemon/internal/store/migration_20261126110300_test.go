package store

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// checkStatesVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it.
const checkStatesVersion = 20261126110300

// checkStatesWayBack is the transaction the header of migration version gives an operator to run
// through psql: its lines from `begin;` through `commit;`, each without the header's marker. A
// header that carries no such block stops the test, since a block this cannot find is one it would
// pass while running nothing.
func checkStatesWayBack(t *testing.T, version int) string {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if migration.Version != version {
			continue
		}
		var block []string
		for _, line := range strings.Split(migration.SQL, "\n") {
			statement, marked := strings.CutPrefix(line, "--   ")
			switch {
			case marked && statement == "begin;":
				block = []string{statement}
			case block != nil && marked:
				block = append(block, statement)
				if statement == "commit;" {
					return strings.Join(block, "\n")
				}
			case block != nil:
				t.Fatalf("the way back in the header of %s ends before its commit;", migration.Name)
			}
		}
		t.Fatalf("the header of %s carries no transaction from begin; through commit;", migration.Name)
	}
	t.Fatalf("no embedded migration is %d", version)
	return ""
}

// 20261126110300 creates the two tables of the check states, empty, and keeps every issue the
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

	exec(checkStatesWayBack(t, checkStatesVersion))
	const left = `select row((select count(*) from issues), (select count(*) from schema_version where version = 20261126110300))::text`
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
		t.Fatalf("(check_states, check_state_sets) after the roll-forward = %v, want %v: no state until its next event", got, want)
	}
}
