package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// seedEntryRun records entry, raised at raisedAt, as the entry role of key stands on, on the run
// whose start raised it (recordtest.SeedEntry), in a transaction of its own, and answers that run.
// A phase worker's entry is its run's: its phases row holds none (record.Store.PutPhase).
func seedEntryRun(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, entry record.RunEntry, raisedAt time.Time) record.Run {
	t.Helper()
	var run record.Run
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if run, err = recordtest.SeedEntry(context.Background(), tx, record.NewStore(), key, role, entry, raisedAt); err != nil {
			t.Fatal(err)
		}
	})
	return run
}

// seedStandingEntry records row, a role's phases row of an issue, standing on entry with task as
// that entry's work, raised at raisedAt, where the role keeps its entry: the architect, which runs
// no step, on that row (record.ArchitectRow), and a phase worker on the run of its step
// (seedEntryRun), its row holding none (record.Store.PutPhase).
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

// entryRun is the run whose start raised the entry role of key stands on now (record.RoleEntryRun,
// over record.Store.EntryRuns), whatever its mark, and the zero Run where role's runs raised none.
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

// roleEntry is the entry role of key stands on: a phase worker's its run's (entryRun), the
// architect's its own phases row's (record.ArchitectRow, phaseRow), 0 where it stands on none.
func roleEntry(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) int64 {
	t.Helper()
	if role == claim.RoleArchitect {
		return phaseRow(t, pool, key, role).Entry
	}
	return entryRun(t, pool, key, role).Entry.Entry
}
