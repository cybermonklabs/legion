package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

// checkStatesSeqVersion is the version of the migration that adds the cursor of the boot's
// catch-up of check states, so the test can migrate through everything before it whatever lands
// beside it; checkStatesSeqRelease names the release it adds, as a failure to read its way back
// names it.
const (
	checkStatesSeqVersion = 20261207134403
	checkStatesSeqRelease = "the release that keeps the cursor of the boot's catch-up of check states"
)

// runTheCheckStatesWaysBack runs on conn, newest first, the way back of this migration, which drops
// issues.check_states_seq, and that of 20261207134402_check_states, which drops check_states and
// check_state_sets, each with its own version row: the cursor's runs with the check states'
// whenever that one runs. A test that walks the ways back of every migration above an older one
// down to that one runs these after the testing move's three (runTheTestingMoveWaysBack), then
// the claim-token releases' three (runTheClaimTokenWaysBack), then
// 20261207001429_production_check_of_each_merge's: the newest to reach main first, regardless of
// migration stamps, the general rule of docs/kubernetes.md.
func runTheCheckStatesWaysBack(t *testing.T, conn *wayBackConn) {
	t.Helper()
	for _, migration := range []struct {
		version int
		release string
	}{{checkStatesSeqVersion, checkStatesSeqRelease}, {checkStatesVersion, checkStatesRelease}} {
		if _, err := conn.run(t, wayBackOf(t, migration.version, migration.release), ""); err != nil {
			t.Fatalf("run the way back of %s: %v", migration.release, err)
		}
	}
}

// 20261207134403 gives every issue the release before recorded a catch-up cursor of 0, so its
// first catch-up reads its event log from the start. The column is nullable with a default of 0
// and refuses a negative number. The release before names no column it adds, and its insert of an
// issue still lands, at 0.
//
// The way back in the header, run as an operator runs it through psql (one exec, the simple
// protocol), drops the column and deletes the migration's own row, keeping every issue; the
// roll-forward's Migrate then applies the migration again, and only it, and every cursor is 0.
func TestTheCheckStatesCursorMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, checkStatesSeqVersion-1)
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
	// The release before's insert names no column this migration adds.
	const releaseBeforesInsert = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values `
	must(releaseBeforesInsert + `('ACME-1', 'ACME-1', 'ACME', 'root', 'testing', 1, 'in_progress', 'A', 3)`)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the check states cursor: %v", err)
	}
	must(releaseBeforesInsert + `('ACME-2', 'ACME-2', 'ACME', 'root', 'testing', 1, 'in_progress', 'B', 4)`)
	const cursors = `select row(key, check_states_seq)::text from issues order by key`
	if got, want := rowsAsText(t, store, cursors), []string{"(ACME-1,0)", "(ACME-2,0)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the catch-up cursors after the migration = %v, want %v", got, want)
	}
	const column = `select row(is_nullable, coalesce(column_default, ''))::text from information_schema.columns
		where table_schema = current_schema() and table_name = 'issues' and column_name = 'check_states_seq'`
	if got, want := rowsAsText(t, store, column), []string{"(YES,0)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("issues.check_states_seq (is_nullable, default) = %v, want %v", got, want)
	}
	if err := exec(`update issues set check_states_seq = -1 where key = 'ACME-1'`); err == nil {
		t.Fatal("issues.check_states_seq took -1, want its check to refuse it")
	}
	must(`update issues set check_states_seq = 7 where key = 'ACME-1'`)

	must(wayBackOf(t, checkStatesSeqVersion, checkStatesSeqRelease))
	const left = `select row((select count(*) from issues), (select count(*) from schema_version where version = 20261207134403),
		(select count(*) from information_schema.columns where table_schema = current_schema() and table_name = 'issues' and column_name = 'check_states_seq'))::text`
	if got, want := rowsAsText(t, store, left), []string{"(2,0,0)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the way back (issues, the migration's row, the cursor column) = %v, want %v: both issues kept, the row and the column gone", got, want)
	}

	applied, err := store.Migrate(ctx)
	if err != nil || applied != 1 {
		t.Fatalf("the roll-forward's migrate applied %d, %v; want the check states cursor's migration alone", applied, err)
	}
	if got, want := rowsAsText(t, store, cursors), []string{"(ACME-1,0)", "(ACME-2,0)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the catch-up cursors after the roll-forward = %v, want %v", got, want)
	}
}
