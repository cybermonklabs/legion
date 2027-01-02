package api

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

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

func entryRunOf(t *testing.T, h *harness, issue string, role claim.Role) record.Run {
	t.Helper()
	run, _ := record.RoleEntryRun(entryRunsOf(t, h, issue), issue, role)
	return run
}
