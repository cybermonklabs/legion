package api

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// seedEntryRun records entry as the entry role of issue stands on, raised now, on the run whose
// start raised it (recordtest.SeedEntry), in a transaction of its own, and answers that run. A
// phase worker's entry is its run's: its phases row holds none (record.Store.PutPhase).
func seedEntryRun(t *testing.T, h *harness, issue string, role claim.Role, entry record.RunEntry) record.Run {
	t.Helper()
	var run record.Run
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		run, err = recordtest.SeedEntry(ctx, tx, record.NewStore(), issue, role, entry, time.Time{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return run
}

// entryRunsOf is the entry runs of issue as the store reads them (record.Store.EntryRuns): of each
// role and place, the run whose start raised the highest entry there.
func entryRunsOf(t *testing.T, h *harness, issue string) []record.Run {
	t.Helper()
	var runs []record.Run
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		runs, err = record.NewStore().EntryRuns(ctx, tx, []string{issue})
		return err
	}); err != nil {
		t.Fatalf("read the entry runs of %s: %v", issue, err)
	}
	return runs
}

// entryRunOf is the run whose start raised the entry role of issue stands on now
// (record.RoleEntryRun, over entryRunsOf), whatever its mark, and the zero Run where role's runs
// raised none.
func entryRunOf(t *testing.T, h *harness, issue string, role claim.Role) record.Run {
	t.Helper()
	run, _ := record.RoleEntryRun(entryRunsOf(t, h, issue), issue, role)
	return run
}
