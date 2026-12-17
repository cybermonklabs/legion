package store

import (
<<<<<<< ours
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// The way back of this release's migration is held to going up, back and up again with nothing
// lost. A migration's test is its own file, as every migration_<version>_test.go here is, so a
// migration that adds a way back adds a test of its own that calls roundTrip; no list of
// migrations is kept here for one to edit (docs/rollbacks/README.md).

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

// The way back of 20261215202014_delivery_shim_record (migrations.WayBack) goes up, back and up
// again: on a database migrated to just below it, the migration, its way back and the migration
// again leave the schema, the versions recorded, the triggers and every row as they stood before
// the first application and after it. The control is a way back with one statement cut out, which
// the comparison must report: the same way back without its drop of shim_record leaves the column
// standing.
func TestEachWayBackRestoresTheDatabaseBeforeItsMigration(t *testing.T) {
	t.Parallel()
	t.Run(strconv.Itoa(deliveryShimRecordVersion), func(t *testing.T) {
		t.Parallel()
		block, err := migrations.WayBack(deliveryShimRecordVersion)
		if err != nil {
			t.Fatal(err)
		}
		store := emptyStore(t)
		migrateThrough(t, store, deliveryShimRecordVersion-1)
		backExtra, backMissing, againExtra, againMissing := roundTrip(t, store, deliveryShimRecordVersion, block)
		if len(backExtra)+len(backMissing) != 0 {
			t.Errorf("after the way back of %d the database holds %q it did not before, and lacks %q",
				deliveryShimRecordVersion, backExtra, backMissing)
		}
		if len(againExtra)+len(againMissing) != 0 {
			t.Errorf("after %d up again the database holds %q it did not after the first, and lacks %q",
				deliveryShimRecordVersion, againExtra, againMissing)
		}
	})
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
||||||| base
=======
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// sliceRoundTripVersions are the migrations the p-agents slice's (A) layer adds (20261214120300 to
// 20261216063446) and, of the earlier migrations whose tests that slice's change moved, each whose
// header carries a way back that gives back the schema before it.
// TestEachWayBackRestoresTheDatabaseBeforeItsMigration holds each of them to going up, back and up
// again with nothing lost.
// The other earlier migrations those tests seed at have no such way back, each as its header says:
// 20261105183200, 20261119232419 and 20261124143026 carry no way back; the ways back of
// 20261111001612 and 20261115194357 delete only the rows the release before cannot read and keep
// the version row; and that of 20261201090000 leaves run_retros_ended_by_check admitting the two
// ends it added, which rows it keeps may hold. The ways back of later migrations that those tests
// run first, newest first, as a rollback does (runTheWaysBack), are held by those tests alone.
var sliceRoundTripVersions = []int{
	ownerStepsVersion, taskHeldVersion, stepRunWaitsVersion, 20261211130303, savedStartPullVersion,
	idleReleaseRemovedVersion, suspensionRemovedVersion, deliveryShimRecordVersion, backstopWakesRemovedVersion,
	silenceDeadlinesVersion,
}

// The versions of the p-agents slice's migrations that tests outside their own files name.
const (
	suspensionRemovedVersion    = 20261214120400
	deliveryShimRecordVersion   = 20261214120500
	backstopWakesRemovedVersion = 20261215144843
	silenceDeadlinesVersion     = 20261216063446
)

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

// Each migration of sliceRoundTripVersions goes up, back and up again: on a database migrated to
// just below it, the migration, the way back its header carries (migrations.WayBack) and the
// migration again leave the schema, the versions recorded, the triggers and every row as they stood
// before the first application and after it. A migration whose header says it carries no way back
// has no round trip, and the test names it. The controls are two ways back with one statement cut
// out, each of which the comparison must report: that of 20261214120500 without its drop of
// shim_record leaves the column standing, and that of 20261214120300 without its create of
// pod_resumes' clock trigger makes the table again with no trigger.
func TestEachWayBackRestoresTheDatabaseBeforeItsMigration(t *testing.T) {
	t.Parallel()
	for _, version := range sliceRoundTripVersions {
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
	t.Run("control: a way back that makes pod_resumes again with no clock trigger", func(t *testing.T) {
		t.Parallel()
		_, missing := brokenWayBack(t, idleReleaseRemovedVersion, idleReleaseRemovedRelease,
			"create trigger pod_resumes_clock_from_at before insert on pod_resumes for each row execute function pod_resumes_clock_from_at();")
		if !slices.ContainsFunc(missing, func(line string) bool {
			return strings.HasPrefix(line, "trigger CREATE TRIGGER pod_resumes_clock_from_at ")
		}) {
			t.Fatalf("the broken way back left the database lacking %q of the one before it, want pod_resumes' clock trigger reported", missing)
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

// A rollback from this release runs the ways back of the p-agents slice's migrations newest first
// (testrollback.Run), as an operator does, and leaves the database of the release before them, a
// database migrated to just below 20261214120300. Migrate then gives back this release's database,
// and its second run of 20261215144843 deletes the backstop's wake the release before queued
// meanwhile. The control is the release before's own database, which differs from this release's
// in more than the versions recorded: the comparison sees the slice's tables, columns and
// constraints.
func TestTheSlicesWaysBackFromThisReleaseLeaveTheReleaseBeforeAndRollForward(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	releaseBefore := emptyStore(t)
	migrateThrough(t, releaseBefore, idleReleaseRemovedVersion-1)
	want := databaseState(t, releaseBefore)

	store := emptyStore(t)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	head := databaseState(t, store)
	if extra, missing := shapeDiff(head, want); !slices.ContainsFunc(slices.Concat(extra, missing), func(line string) bool {
		return !strings.HasPrefix(line, "version ")
	}) {
		t.Fatalf("this release's database differs from the release before's in its versions alone (%q, %q): the comparison cannot see the slice's schema", extra, missing)
	}
	runTheWaysBack(t, openWayBackConn(t, store), idleReleaseRemovedVersion-1, 0, "LEGION")
	if extra, missing := shapeDiff(databaseState(t, store), want); len(extra)+len(missing) != 0 {
		t.Fatalf("after the slice's ways back the database holds %q the release before's does not, and lacks %q", extra, missing)
	}
	// The release before arms backstops again, and the start a due one queues waits in the outbox
	// while the project stands paused for the roll forward, which deletes it: this release refuses
	// its wake kind.
	execAll(t, store, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('supervise', 'LEGION-1',
		'{"op":"start","tree":"LEGION-1","role":"implementer","generation":1,"task":"The backstop came due.","wakeKind":"backstop","wakeDetail":"the backstop of LEGION-1"}',
		0, now(), '')`)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the ways back: %v", err)
	}
	if left := rowsAsText(t, store, `select payload::text from outbox where payload->>'wakeKind' = 'backstop'`); len(left) != 0 {
		t.Fatalf("after the roll forward the outbox still holds the backstop's wake %q, which this release refuses to decode", left)
	}
	if extra, missing := shapeDiff(databaseState(t, store), head); len(extra)+len(missing) != 0 {
		t.Fatalf("after the roll forward the database holds %q this release's does not, and lacks %q", extra, missing)
	}
>>>>>>> theirs
}
