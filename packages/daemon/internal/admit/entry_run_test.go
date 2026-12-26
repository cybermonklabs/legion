package admit

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func seedEntryRun(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, entry record.RunEntry, raisedAt time.Time) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := recordtest.SeedEntry(context.Background(), tx, record.NewStore(), key, role, entry, raisedAt); err != nil {
			t.Fatal(err)
		}
	})
}

func raiseOwedEntry(t *testing.T, tx pgx.Tx, key string, role claim.Role, entry int64, task string) int64 {
	t.Helper()
	ctx, records := context.Background(), record.NewStore()
	current, err := records.Issue(ctx, tx, key)
	if err != nil || current == nil {
		t.Fatalf("read %s to raise its %s's entry: %v (recorded %t)", key, role, err, current != nil)
	}
	open, err := records.OpenRuns(ctx, tx, []string{key})
	if err != nil {
		t.Fatalf("read the open runs of %s: %v", key, err)
	}
	if !slices.ContainsFunc(open, func(run record.Run) bool {
		return run.Role == role && run.Ref.Generation() == current.Generation
	}) {
		return entry
	}
	run, err := recordtest.SeedEntry(ctx, tx, records, key, role, record.RunEntry{Entry: entry, Task: task, Given: task}, fixedNow)
	if err != nil {
		t.Fatalf("raise entry %d of %s's %s: %v", entry, key, role, err)
	}
	return run.Entry.Entry
}

func seedStandingEntry(t *testing.T, pool *pgxpool.Pool, row record.PhaseRow, entry int64, task string, raisedAt time.Time) {
	t.Helper()
	if row.Role == claim.RoleArchitect {
		row.Entry, row.EntryTask, row.EntryRaisedAt = entry, task, raisedAt
	}
	spSeedPhase(t, pool, row)
	if row.Role != claim.RoleArchitect {
		seedEntryRun(t, pool, row.Issue, row.Role, record.RunEntry{Entry: entry, Task: task}, raisedAt)
	}
}

func entryRun(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) record.Run {
	t.Helper()
	var run record.Run
	inTx(t, pool, func(tx pgx.Tx) {
		runs, err := record.NewStore().EntryRuns(context.Background(), tx, []string{key})
		if err != nil {
			t.Fatalf("read the entry runs of %s: %v", key, err)
		}
		run, _ = record.RoleEntryRun(runs, key, role)
	})
	return run
}

func roleEntry(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) int64 {
	t.Helper()
	entry, _ := entryOf(t, pool, key, role)
	return entry
}
