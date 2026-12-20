package store

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// bootReleaseVersion is the version of the migration this file tests.
const bootReleaseVersion = 20261217084909

// 20261217084909 adds daemon_boot.release, null on every boot the table holds, so the first boot
// after it reads the release before as not known and runs the repair of the open production checks
// once. RecordBootRelease writes a boot's release, and PreviousBootRelease reads the release of the
// project's newest boot before a given one: not known where none is recorded or where that boot
// recorded none, its release where it did, and never another project's boot. Its way back, the
// last paragraph of the migration's header (migrations.WayBack), drops the column and deletes the
// migration's version row, so the release before's insert still lands and the roll-forward adds the
// column again, null on every boot.
func TestTheBootReleaseComesNullAndItsWayBackLetsItComeAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, bootReleaseVersion-1)
	at := time.Date(2026, 12, 16, 16, 50, 0, 0, time.UTC)
	// The release before's insert names these columns and no other (insertBoot).
	insert := func(project string) int64 {
		t.Helper()
		var id int64
		if err := st.Pool().QueryRow(ctx, `insert into daemon_boot (project, started_at) values ($1, $2) returning id`, project, at).Scan(&id); err != nil {
			t.Fatalf("insert a boot of %s: %v", project, err)
		}
		return id
	}
	earlier := insert("LEGION")
	migrateThrough(t, st, bootReleaseVersion)
	previous := func(boot int64) (string, bool) {
		t.Helper()
		var release string
		var known bool
		if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			release, known, err = PreviousBootRelease(ctx, tx, "LEGION", boot)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return release, known
	}
	first := insert("LEGION")
	if release, known := previous(first); known {
		t.Fatalf("the boot before the first after the migration reads release %q, want it not known: the migration found it null", release)
	}
	if release, known := previous(earlier); known {
		t.Fatalf("the first boot of the project reads release %q before it, want none known", release)
	}
	record := func(boot int64, release string) error {
		return Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error { return RecordBootRelease(ctx, tx, boot, release) })
	}
	if err := record(first, "v2"); err != nil {
		t.Fatalf("record the release of boot %d: %v", first, err)
	}
	insert("OTHER")
	second := insert("LEGION")
	if release, known := previous(second); !known || release != "v2" {
		t.Fatalf("the boot before boot %d reads release %q (known %t), want v2: another project's boot is no boot of this one", second, release, known)
	}
	if err := record(1<<40, "v2"); err == nil {
		t.Fatal("recording the release of a boot no row carries was taken, want it refused")
	}

	if _, err := st.Pool().Exec(ctx, wayBackOf(t, bootReleaseVersion, "the release that records the release each boot ran")); err != nil {
		t.Fatalf("the way back: %v", err)
	}
	const column = `select count(*)::text from information_schema.columns where table_name = 'daemon_boot' and column_name = 'release'`
	if got := rowsAsText(t, st, column); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("after the way back the column = %v, want none", got)
	}
	insert("LEGION")
	migrateThrough(t, st, bootReleaseVersion)
	if got := rowsAsText(t, st, `select count(*)::text from daemon_boot where release is not null`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("boots naming a release after the roll-forward = %v, want none", got)
	}
}
