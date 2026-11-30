package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

// checkStateSerialsVersion is the version of the migration this file tests, so the test can
// migrate through everything before it whatever lands beside it.
const checkStateSerialsVersion = 20261130205627

// checkStateSerialsRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const checkStateSerialsRelease = "the release that holds the serials of the check state events it applied"

// 20261130205627 creates check_state_serials, empty, beside every issue the release before
// recorded, and its check refuses a serial below 1. The release before names no such table, and
// its insert of an issue still lands. It sets every cursor of the boot's catch-up of check states
// back to 0, a cursor a boot of the release before raised among them, so the first boot of this
// release reads each issue's event log from the start and holds the serial of every state event an
// earlier boot read (daemon's TestTheFirstBootAfterTheUpgradeHoldsTheSerialsAnEarlierBootRead).
//
// The way back in the header (migrations.WayBack), run as an operator runs it through psql (one
// exec, the simple protocol), drops the table and deletes the migration's own row, keeping every
// issue; the roll-forward's Migrate then applies the migration again, and only it, the table comes
// back empty, and every cursor the release before raised after the way back is 0 again.
func TestTheCheckStateSerialsMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, checkStateSerialsVersion-1)
	exec := func(statement string) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("run %q: %v", statement, err)
		}
	}
	// The release before's insert of an issue.
	const releaseBeforesInsert = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values `
	exec(releaseBeforesInsert + `('ACME-1', 'ACME-1', 'ACME', 'root', 'testing', 1, 'in_progress', 'A', 3)`)
	// The release before's boot read ACME-1's state events through sequence 9.
	exec(`update issues set check_states_seq = 9 where key = 'ACME-1'`)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the check state serials: %v", err)
	}
	exec(releaseBeforesInsert + `('ACME-2', 'ACME-2', 'ACME', 'root', 'testing', 1, 'in_progress', 'B', 4)`)
	const cursors = `select row(key, check_states_seq)::text from issues order by key`
	if got, want := rowsAsText(t, store, cursors), []string{"(ACME-1,0)", "(ACME-2,0)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the catch-up cursors after the migration = %v, want %v: the release before's cursor set back to 0", got, want)
	}
	const table = `select coalesce(to_regclass('check_state_serials')::text, '')`
	if got, want := rowsAsText(t, store, table), []string{"check_state_serials"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the table after the migration = %v, want %v", got, want)
	}
	exec(`insert into check_state_serials (issue, serial) values ('ACME-1', 1), ('ACME-1', 2)`)
	if _, err := store.Pool().Exec(ctx, `insert into check_state_serials (issue, serial) values ('ACME-1', 0)`); err == nil {
		t.Fatal("check_state_serials took serial 0, want the column's check to refuse a serial below 1")
	}

	exec(wayBackOf(t, checkStateSerialsVersion, checkStateSerialsRelease))
	const left = `select row((select count(*) from issues), (select count(*) from schema_version where version = 20261130205627))::text`
	if got, want := rowsAsText(t, store, table), []string{""}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the table after the way back = %v, want none", got)
	}
	if got, want := rowsAsText(t, store, left), []string{"(2,0)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the way back (issues, the migration's row) = %v, want %v: both issues kept, the row gone", got, want)
	}
	// The release before runs after the way back, and its boot reads both logs again.
	exec(`update issues set check_states_seq = 5`)

	applied, err := store.Migrate(ctx)
	if err != nil || applied != 1 {
		t.Fatalf("the roll-forward's migrate applied %d, %v; want the check state serials' migration alone", applied, err)
	}
	if got, want := rowsAsText(t, store, `select count(*)::text from check_state_serials`), []string{"0"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("check_state_serials after the roll-forward holds %v rows, want none until the roll-forward's first boot", got)
	}
	if got, want := rowsAsText(t, store, cursors), []string{"(ACME-1,0)", "(ACME-2,0)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the catch-up cursors after the roll-forward = %v, want %v: set back to 0 again", got, want)
	}
}
