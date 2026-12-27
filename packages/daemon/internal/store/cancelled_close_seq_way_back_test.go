package store

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const cancelledCloseSeqVersion = 20261226170908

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
