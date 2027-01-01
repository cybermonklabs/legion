package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const bootReleaseVersion = 20261217084909

func TestTheBootReleaseComesNullAndItsWayBackLetsItComeAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, bootReleaseVersion-1)
	at := time.Date(2026, 12, 16, 16, 50, 0, 0, time.UTC)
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
		var stored *string
		err := st.Pool().QueryRow(ctx, `select release from daemon_boot where project = 'LEGION' and id < $1 order by id desc limit 1`, boot).Scan(&stored)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && stored == nil) {
			return "", false
		}
		if err != nil {
			t.Fatal(err)
		}
		return *stored, true
	}
	first := insert("LEGION")
	if release, known := previous(first); known {
		t.Fatalf("the boot before the first after the migration reads release %q, want it not known: the migration found it null", release)
	}
	if release, known := previous(earlier); known {
		t.Fatalf("the first boot of the project reads release %q before it, want none known", release)
	}
	if _, err := st.Pool().Exec(ctx, `update daemon_boot set release = 'v2' where id = $1`, first); err != nil {
		t.Fatalf("record the release of boot %d: %v", first, err)
	}
	insert("OTHER")
	second := insert("LEGION")
	if release, known := previous(second); !known || release != "v2" {
		t.Fatalf("the boot before boot %d reads release %q (known %t), want v2: another project's boot is no boot of this one", second, release, known)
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
