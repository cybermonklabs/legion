package store

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const deliveryShimRecordVersion = 20261215202014

const wakeTrustPrivacyVersion = 20261224231503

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

func roundTrip(t *testing.T, store *Store, version int, block string) (backExtra, backMissing, againExtra, againMissing []string) {
	t.Helper()
	before := databaseState(t, store)
	if applied := migrateThrough(t, store, version); applied != 1 {
		t.Fatalf("the migration up applied %d migrations, want %d alone", applied, version)
	}
	after := databaseState(t, store)
	if extra, missing := shapeDiff(after, before); len(missing) == 0 && slices.Equal(extra, []string{"version " + strconv.Itoa(version)}) {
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
	t.Run(strconv.Itoa(wakeTrustPrivacyVersion), func(t *testing.T) {
		t.Parallel()
		block, err := migrations.WayBack(wakeTrustPrivacyVersion)
		if err != nil {
			t.Fatal(err)
		}
		store := emptyStore(t)
		migrateThrough(t, store, wakeTrustPrivacyVersion-1)
		if _, err := store.Pool().Exec(t.Context(), `insert into wake_trust (project, stream_id, boundary, private)
			values ('LEGION', 'notifications-incarnation', 41, false)`); err != nil {
			t.Fatal(err)
		}
		backExtra, backMissing, againExtra, againMissing := roundTrip(t, store, wakeTrustPrivacyVersion, block)
		if len(backExtra)+len(backMissing) != 0 {
			t.Errorf("after the way back of %d the database holds %q it did not before, and lacks %q",
				wakeTrustPrivacyVersion, backExtra, backMissing)
		}
		if len(againExtra)+len(againMissing) != 0 {
			t.Errorf("after %d up again the database holds %q it did not after the first, and lacks %q",
				wakeTrustPrivacyVersion, againExtra, againMissing)
		}
	})
	t.Run("control: a way back that leaves the privacy column's default", func(t *testing.T) {
		t.Parallel()
		extra, _ := brokenWayBack(t, wakeTrustPrivacyVersion, "the release that stores each project's wake privacy",
			"alter table wake_trust alter column private drop default;")
		if !slices.ContainsFunc(extra, func(line string) bool { return strings.HasPrefix(line, "column wake_trust.private ") }) {
			t.Fatalf("the broken way back left %q beside the database before it, want the private column reported", extra)
		}
	})
}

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
