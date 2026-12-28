package store

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const cancelledCloseSeqVersion = 20261228094204

// firstCancelledCloseSeqVersion is the stamp 11ee4647 gave the file, and cancelledCloseSeqStatement
// is the whole of the file it published at that stamp.
const (
	firstCancelledCloseSeqVersion = 20261226170908
	cancelledCloseSeqStatement    = "alter table dispatch_issues add column cancelled_close_seq bigint not null default 0;\n"
)

// A store migrated with the file at its first stamp records 20261226170908 and holds the column.
// This binary applies the restamped file over it: the file adds the column only where it is not
// there, so the migration applies, the column stands once, and both version rows stand.
func TestAStoreMigratedWithTheFirstStampOfCancelledCloseSeqTakesTheRestampedFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	first := make([]migrations.Migration, 0, len(all))
	for _, m := range all {
		if m.Version == cancelledCloseSeqVersion {
			m.Version = firstCancelledCloseSeqVersion
			m.Name = "20261226170908_dispatch_cancelled_close_seq.up.sql"
			m.SQL = cancelledCloseSeqStatement
		}
		first = append(first, m)
	}
	slices.SortFunc(first, func(a, b migrations.Migration) int { return cmp.Compare(a.Version, b.Version) })
	store := emptyStore(t)
	if _, err := store.pool.pg.Migrate(ctx, first); err != nil {
		t.Fatalf("migrate with the file at its first stamp: %v", err)
	}
	counts := func() (columns, firstRows, rows int) {
		t.Helper()
		if err := store.Pool().QueryRow(ctx, `select
			(select count(*) from pg_attribute where attrelid = 'dispatch_issues'::regclass and attname = 'cancelled_close_seq' and not attisdropped),
			(select count(*) from schema_version where version = $1),
			(select count(*) from schema_version where version = $2)`, firstCancelledCloseSeqVersion, cancelledCloseSeqVersion).Scan(&columns, &firstRows, &rows); err != nil {
			t.Fatalf("read the column and the version rows: %v", err)
		}
		return columns, firstRows, rows
	}
	if columns, firstRows, rows := counts(); columns != 1 || firstRows != 1 || rows != 0 {
		t.Fatalf("after the first stamp the column stands %d times, its version row %d times and the restamped row %d times, want 1, 1 and 0", columns, firstRows, rows)
	}
	// Control: the statement as first published fails on this store, so the restamped file applies
	// below only because it adds the column where it is not there.
	var duplicate *pgconn.PgError
	if _, err := store.Pool().Exec(ctx, cancelledCloseSeqStatement); !errors.As(err, &duplicate) || duplicate.Code != "42701" {
		t.Fatalf("the first statement over the migrated store = %v, want duplicate_column (42701)", err)
	}
	applied, err := store.Migrate(ctx)
	if err != nil {
		t.Fatalf("this binary's migrate over a store migrated with the first stamp: %v", err)
	}
	if columns, firstRows, rows := counts(); applied != 1 || columns != 1 || firstRows != 1 || rows != 1 {
		t.Fatalf("this binary applied %d migrations and left the column %d times, the first version row %d times and the restamped row %d times, want 1, 1, 1 and 1", applied, columns, firstRows, rows)
	}
}

// The way back of 20261228094204 drops dispatch_issues.cancelled_close_seq and its version row, runs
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
