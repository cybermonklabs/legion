package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

// checkStateSerialsVersion is the version of the migration this file tests, so the test can
// migrate through everything before it whatever lands beside it.
const checkStateSerialsVersion = 20261220145249

// checkStateSerialsRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const checkStateSerialsRelease = "the release that holds the serials of the check state events it applied"

// 20261220145249 creates check_state_serials, empty, beside every issue the release before
// recorded, and its check refuses a serial below 1. It creates check_state_through, empty, the
// serial through which the daemon holds every state event of an issue, and its check refuses a
// negative one. The release before names neither table, and its insert of an issue still lands. It
// sets every cursor of the boot's catch-up of check states back to 0, a cursor a boot of the
// release before raised among them, so the first boot of this release reads each log the catch-up
// reads from the start and holds the serial of every state event an earlier boot read.
//
// The way back in the header (migrations.WayBack), run as an operator runs it through psql (one
// exec, the simple protocol), after that of 20261223131850_check_state_serials_fence, as a
// rollback runs them, drops both tables, deletes each queued testing_head_read and
// testing_wait_bound row, which the release before does not decode, and deletes the migration's own
// row, keeping every issue and every other outbox row; the roll-forward's Migrate then applies the
// two migrations again, and only them, both tables come back empty with their four fence triggers,
// and every cursor the release before raised after the way back is 0 again.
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
	const tables = `select row(to_regclass('check_state_serials')::text, to_regclass('check_state_through')::text)::text`
	if got, want := rowsAsText(t, store, tables), []string{"(check_state_serials,check_state_through)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the tables after the migration = %v, want %v", got, want)
	}
	if got, want := rowsAsText(t, store, `select count(*)::text from check_state_through`), []string{"0"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("check_state_through after the migration holds %v rows, want none", got)
	}
	exec(`insert into check_state_serials (issue, serial) values ('ACME-1', 1), ('ACME-1', 2)`)
	if _, err := store.Pool().Exec(ctx, `insert into check_state_serials (issue, serial) values ('ACME-1', 0)`); err == nil {
		t.Fatal("check_state_serials took serial 0, want the column's check to refuse a serial below 1")
	}
	exec(`insert into check_state_through (issue, through) values ('ACME-1', 0), ('ACME-3', 12)`)
	if _, err := store.Pool().Exec(ctx, `insert into check_state_through (issue, through) values ('ACME-4', -1)`); err == nil {
		t.Fatal("check_state_through took through -1, want the column's check to refuse a negative serial")
	}
	exec(`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('notice', 'ACME-1', '{"kind":"task-stopped","role":"implementer"}', 0, now(), ''),
		('testing_head_read', 'ACME-1', '{"entry":1,"completed_at":"2026-12-15T00:00:00Z","record":"test-1","serial":3,"tested":"abc","repo":"acme/widgets","number":7}', 0, now(), ''),
		('testing_wait_bound', 'ACME-1', '{"entry":1,"completed_at":"2026-12-15T00:00:00Z","record":"test-1","serial":3,"tested":"abc"}', 0, now(), ''),
		('conflict_confirm', 'ACME-1', '{"number":7,"head":"abc","firstReadAt":"2026-12-15T00:00:00Z"}', 0, now(), '')`)

	exec(wayBackOf(t, checkStateSerialsFenceVersion, checkStateSerialsFenceRelease))
	exec(wayBackOf(t, checkStateSerialsVersion, checkStateSerialsRelease))
	const left = `select row((select count(*) from issues), (select count(*) from schema_version where version = 20261220145249))::text`
	if got, want := rowsAsText(t, store, tables), []string{"(,)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the tables after the way back = %v, want none", got)
	}
	if got, want := rowsAsText(t, store, left), []string{"(2,0)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the way back (issues, the migration's row) = %v, want %v: both issues kept, the row gone", got, want)
	}
	if got, want := rowsAsText(t, store, `select kind from outbox where issue = 'ACME-1' order by id`), []string{"notice", "conflict_confirm"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the outbox after the way back holds the kinds %v, want %v: each testing_head_read and testing_wait_bound row deleted, every other row kept", got, want)
	}
	// The release before runs after the way back, and its boot reads both logs again.
	exec(`update issues set check_states_seq = 5`)

	applied, err := store.Migrate(ctx)
	if err != nil || applied != 2 {
		t.Fatalf("the roll-forward's migrate applied %d, %v; want the check state serials' migration and its fence's alone", applied, err)
	}
	const triggers = `select t.tgname::text from pg_trigger t
		where t.tgrelid in ('check_state_serials'::regclass, 'check_state_through'::regclass) and not t.tgisinternal order by 1`
	if got, want := rowsAsText(t, store, triggers), []string{"check_state_serials_tree_fence", "check_state_serials_truncate_fence",
		"check_state_through_tree_fence", "check_state_through_truncate_fence"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the triggers of the two tables after the roll-forward = %v, want %v", got, want)
	}
	if got, want := rowsAsText(t, store, `select row((select count(*) from check_state_serials), (select count(*) from check_state_through))::text`), []string{"(0,0)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("(check_state_serials, check_state_through) after the roll-forward hold %v rows, want none until the roll-forward's first boot", got)
	}
	if got, want := rowsAsText(t, store, cursors), []string{"(ACME-1,0)", "(ACME-2,0)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the catch-up cursors after the roll-forward = %v, want %v: set back to 0 again", got, want)
	}
}
