package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const cancelledCloseSeqVersion = 20261226170908

// cancelledCloseSeqStatement is the whole of 20261226170908 as 11ee4647 published it, before its
// header gained the way back.
const cancelledCloseSeqStatement = "alter table dispatch_issues add column cancelled_close_seq bigint not null default 0;\n"

// A store migrated with 20261226170908 as first published records its version, and this binary, whose
// file adds only a header of comments before the same statement, skips it: the version row and the
// column stand once, and nothing runs again.
func TestAStoreMigratedWithTheOriginalCancelledCloseSeqFileSkipsItUnderThisBinary(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	original := make([]migrations.Migration, 0, len(all))
	for _, m := range all {
		if m.Version == cancelledCloseSeqVersion {
			if !strings.HasSuffix(m.SQL, "\n"+cancelledCloseSeqStatement) || !strings.HasPrefix(m.SQL, "--") {
				t.Fatalf("this binary's %s is not a header of comments before the published statement:\n%s", m.Name, m.SQL)
			}
			m.SQL = cancelledCloseSeqStatement
		}
		original = append(original, m)
	}
	store := emptyStore(t)
	if _, err := store.pool.pg.Migrate(ctx, original); err != nil {
		t.Fatalf("migrate with the published file: %v", err)
	}
	counts := func() (columns, versions int) {
		t.Helper()
		if err := store.Pool().QueryRow(ctx, `select
			(select count(*) from pg_attribute where attrelid = 'dispatch_issues'::regclass and attname = 'cancelled_close_seq' and not attisdropped),
			(select count(*) from schema_version where version = $1)`, cancelledCloseSeqVersion).Scan(&columns, &versions); err != nil {
			t.Fatalf("read the column and the version row: %v", err)
		}
		return columns, versions
	}
	if columns, versions := counts(); columns != 1 || versions != 1 {
		t.Fatalf("after the published file the column stands %d times and the version row %d times, want 1 and 1", columns, versions)
	}
	applied, err := store.Migrate(ctx)
	if err != nil {
		t.Fatalf("this binary's migrate over a store the published file migrated: %v", err)
	}
	if columns, versions := counts(); applied != 0 || columns != 1 || versions != 1 {
		t.Fatalf("this binary applied %d migrations and left the column %d times and the version row %d times, want 0, 1 and 1", applied, columns, versions)
	}
	// Control: were the version not recorded, this binary would run the statement again and fail on the
	// column that stands, so the skip above is the recorded version at work.
	if _, err := store.Pool().Exec(ctx, `delete from schema_version where version = $1`, cancelledCloseSeqVersion); err != nil {
		t.Fatal(err)
	}
	var duplicate *pgconn.PgError
	if _, err := store.Migrate(ctx); !errors.As(err, &duplicate) || duplicate.Code != "42701" {
		t.Fatalf("migrate with the version row gone = %v, want the statement to run again and fail with duplicate_column (42701)", err)
	}
}

// The way back of 20261226170908 drops dispatch_issues.cancelled_close_seq and its version row, runs
// again with no error, and leaves a store that the next Migrate brings forward again.
func TestTheCancelledCloseSeqWayBackDropsItsColumnAndAMigrateAddsItAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	state := func() (column, version bool) {
		t.Helper()
		if err := store.Pool().QueryRow(ctx, `select
			exists (select from pg_attribute where attrelid = 'dispatch_issues'::regclass and attname = 'cancelled_close_seq' and not attisdropped),
			exists (select from schema_version where version = $1)`, cancelledCloseSeqVersion).Scan(&column, &version); err != nil {
			t.Fatalf("read the column and the version row: %v", err)
		}
		return column, version
	}
	if column, version := state(); !column || !version {
		t.Fatalf("after Migrate the column stands %t and the version row %t, want both, or this test would run the way back on nothing", column, version)
	}
	wayBack, err := migrations.WayBack(cancelledCloseSeqVersion)
	if err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		if _, err := store.Pool().Exec(ctx, wayBack); err != nil {
			t.Fatalf("run %d of the way back: %v", run, err)
		}
		if column, version := state(); column || version {
			t.Fatalf("after run %d of the way back the column stands %t and the version row %t, want neither", run, column, version)
		}
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate after the way back: %v", err)
	}
	if column, version := state(); !column || !version {
		t.Fatalf("after the way back and Migrate the column stands %t and the version row %t, want both", column, version)
	}
}
