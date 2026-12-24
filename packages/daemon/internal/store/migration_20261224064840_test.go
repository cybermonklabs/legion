package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

const (
	checkStatesSerialVersion = 20261224064840
	checkStatesSerialRelease = "the release that raises the cursor of the boot's catch-up of check states as state events apply"
)

func TestTheCheckStatesSerialMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, checkStatesSerialVersion-1)
	exec := func(statement string) error {
		t.Helper()
		_, err := store.Pool().Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol)
		return err
	}
	must := func(statement string) {
		t.Helper()
		if err := exec(statement); err != nil {
			t.Fatalf("run %q: %v", statement, err)
		}
	}
	const releaseBeforesInsert = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, check_states_seq) values `
	must(releaseBeforesInsert + `('ACME-1', 'ACME-1', 'ACME', 'root', 'testing', 1, 'in_progress', 'A', 3, 7)`)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the check states serial: %v", err)
	}
	must(releaseBeforesInsert + `('ACME-2', 'ACME-2', 'ACME', 'root', 'testing', 1, 'in_progress', 'B', 4, 0)`)
	const serials = `select row(key, check_states_seq, check_states_serial)::text from issues order by key`
	if got, want := rowsAsText(t, store, serials), []string{"(ACME-1,7,0)", "(ACME-2,0,0)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the cursors and serials after the migration = %v, want %v: each cursor kept, each serial 0", got, want)
	}
	if err := exec(`update issues set check_states_serial = -1 where key = 'ACME-1'`); err == nil {
		t.Fatal("issues.check_states_serial took -1, want its check to refuse it")
	}
	if err := exec(`update issues set check_states_serial = null where key = 'ACME-1'`); err == nil {
		t.Fatal("issues.check_states_serial took null, want it refused")
	}
	must(`update issues set check_states_serial = 5 where key = 'ACME-1'`)

	must(wayBackOf(t, checkStatesSerialVersion, checkStatesSerialRelease))
	const left = `select row((select count(*) from issues), (select count(*) from schema_version where version = 20261224064840),
		(select count(*) from information_schema.columns where table_schema = current_schema() and table_name = 'issues' and column_name = 'check_states_serial'),
		(select check_states_seq from issues where key = 'ACME-1'))::text`
	if got, want := rowsAsText(t, store, left), []string{"(2,0,0,7)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the way back (issues, the migration's row, the serial column, ACME-1's cursor) = %v, want %v: both issues and the cursor kept, the row and the column gone", got, want)
	}

	applied, err := store.Migrate(ctx)
	if err != nil || applied != 1 {
		t.Fatalf("the roll-forward's migrate applied %d, %v; want the check states serial's migration alone", applied, err)
	}
	if got, want := rowsAsText(t, store, serials), []string{"(ACME-1,7,0)", "(ACME-2,0,0)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the cursors and serials after the roll-forward = %v, want %v", got, want)
	}
}
