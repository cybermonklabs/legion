package store

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// roundTripVersions are the migrations whose header carries a way back that gives back the schema
// before it, and that TestEachWayBackRestoresTheDatabaseBeforeItsMigration holds to going up, back
// and up again with nothing lost. A change that adds such a migration adds its row here.
var roundTripVersions = []int{
	deliveryShimRecordVersion,
}

// deliveryShimRecordVersion is 20261215202014_delivery_shim_record.up.sql, which tests outside its
// own file name: a test that stops at an earlier version and then reads or writes a claim through
// this release's code applies it first, since that code names pending_task_deliveries.shim_record.
const deliveryShimRecordVersion = 20261215202014

// databaseState is what a round trip of a migration must give back: the schema as schemaShape
// reads it, the versions recorded among it, each trigger, and each row of each table but
// schema_version, whose applied time a second application writes again (its versions are in the
// shape).
func databaseState(t *testing.T, store *Store) []string {
	t.Helper()
	state := schemaShape(t, store)
	state = append(state, rowsAsText(t, store, `select 'trigger ' || pg_get_triggerdef(tg.oid) from pg_trigger tg
		join pg_class c on c.oid = tg.tgrelid where c.relnamespace = current_schema()::regnamespace and not tg.tgisinternal`)...)
	tables := rowsAsText(t, store, `select table_name::text from information_schema.tables
		where table_schema = current_schema() and table_type = 'BASE TABLE' and table_name <> 'schema_version' order by 1`)
	if len(tables) == 0 {
		t.Fatal("the database holds no table: the state read nothing")
	}
	for _, table := range tables {
		for _, row := range rowsAsText(t, store, `select row(t.*)::text from `+pgx.Identifier{table}.Sanitize()+` t order by 1`) {
			state = append(state, "row "+table+" "+row)
		}
	}
	slices.Sort(state)
	return state
}

// roundTrip runs the migration version up on store, which stands just below it, then block, its
// way back, then the migration up again, and answers what the database holds that it should not,
// and lacks that it should, after the way back and after the second application. The way back runs
// as an operator runs it for the project LEGION, as testrollback runs a block that names a project.
func roundTrip(t *testing.T, store *Store, version int, block string) (backExtra, backMissing, againExtra, againMissing []string) {
	t.Helper()
	before := databaseState(t, store)
	if applied := migrateThrough(t, store, version); applied != 1 {
		t.Fatalf("the migration up applied %d migrations, want %d alone", applied, version)
	}
	after := databaseState(t, store)
	if extra, missing := shapeDiff(after, before); len(missing) == 0 && slices.Equal(extra, []string{"version " + strconv.Itoa(version)}) {
		// A migration that converts rows alone changes nothing an empty database holds; its own
		// test seeds the rows it converts.
		t.Logf("migration %d changed nothing an empty database holds but its version row: the round trip compares that row alone", version)
	}
	if err := runWayBack(t, store, strings.ReplaceAll(block, "<PROJECT>", "LEGION")); err != nil {
		t.Fatalf("run the way back of %d: %v", version, err)
	}
	backExtra, backMissing = shapeDiff(databaseState(t, store), before)
	if applied := migrateThrough(t, store, version); applied != 1 {
		t.Fatalf("the migration up again applied %d migrations, want %d alone", applied, version)
	}
	againExtra, againMissing = shapeDiff(databaseState(t, store), after)
	return backExtra, backMissing, againExtra, againMissing
}

// Each migration of roundTripVersions goes up, back and up again: on a database migrated to just
// below it, the migration, the way back its header carries (migrations.WayBack) and the migration
// again leave the schema, the versions recorded, the triggers and every row as they stood before
// the first application and after it. A migration whose header says it carries no way back has no
// round trip, and the test names it. The control is a way back with one statement cut out, which
// the comparison must report: that of 20261215202014 without its drop of shim_record leaves the
// column standing.
func TestEachWayBackRestoresTheDatabaseBeforeItsMigration(t *testing.T) {
	t.Parallel()
	for _, version := range roundTripVersions {
		t.Run(strconv.Itoa(version), func(t *testing.T) {
			t.Parallel()
			block, err := migrations.WayBack(version)
			if errors.Is(err, migrations.ErrNoWayBack) {
				t.Logf("migration %d carries no way back by its header, so a rollback past it runs nothing for it", version)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			store := emptyStore(t)
			migrateThrough(t, store, version-1)
			backExtra, backMissing, againExtra, againMissing := roundTrip(t, store, version, block)
			if len(backExtra)+len(backMissing) != 0 {
				t.Errorf("after the way back of %d the database holds %q it did not before, and lacks %q", version, backExtra, backMissing)
			}
			if len(againExtra)+len(againMissing) != 0 {
				t.Errorf("after %d up again the database holds %q it did not after the first, and lacks %q", version, againExtra, againMissing)
			}
		})
	}
	t.Run("control: a way back that leaves shim_record standing", func(t *testing.T) {
		t.Parallel()
		extra, _ := brokenWayBack(t, deliveryShimRecordVersion, "the release whose delivery stores the shim's record",
			"alter table pending_task_deliveries drop column if exists shim_record;")
		if !slices.ContainsFunc(extra, func(line string) bool { return strings.HasPrefix(line, "column pending_task_deliveries.shim_record ") }) {
			t.Fatalf("the broken way back left %q beside the database before it, want the shim_record column reported", extra)
		}
	})
}

// brokenWayBack runs, on a database migrated to just below version, the migration and then its way
// back, named by what, with the statement take cut out, and answers what the database then holds
// that it did not before the migration, and what it lacks.
func brokenWayBack(t *testing.T, version int, what, take string) (extra, missing []string) {
	t.Helper()
	block := wayBackOf(t, version, what)
	broken := strings.Replace(block, take, "", 1)
	if broken == block {
		t.Fatalf("the way back of %d holds no %q to cut out", version, take)
	}
	store := emptyStore(t)
	migrateThrough(t, store, version-1)
	before := databaseState(t, store)
	migrateThrough(t, store, version)
	if err := runWayBack(t, store, broken); err != nil {
		t.Fatalf("run the broken way back of %d: %v", version, err)
	}
	return shapeDiff(databaseState(t, store), before)
}
