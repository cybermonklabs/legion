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

// seedEntryRun records entry, raised at raisedAt, as the entry role of key stands on, on the run
// whose start raised it (recordtest.SeedEntry), in a transaction of its own. A phase worker's
// entry is its run's: its phases row holds none (record.Store.PutPhase).
func seedEntryRun(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, entry record.RunEntry, raisedAt time.Time) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := recordtest.SeedEntry(context.Background(), tx, record.NewStore(), key, role, entry, raisedAt); err != nil {
			t.Fatal(err)
		}
	})
}

// raiseOwedEntry raises entry as the entry role of key stands on, with task as its work and the
// task given for it, on the open run of role's step, in tx: what the entry into a phase writes
// (workflow's enter) before the start it queues names that entry (workflow's startOne, then
// started), so the owed row and its run are one work, as the run fence reads them (record's
// queuedStartStandsSQL). It answers the entry the run serves. Where role works no open run at the
// issue's generation — a row of a phase the issue has moved past — it raises none and answers
// entry, which no run serves, so that row stands for nothing as it would in production.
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

// roleEntry is the entry role of key stands on (entryOf): a phase worker's its run's, the
// architect's its own phases row's, 0 where it stands on none.
func roleEntry(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) int64 {
	t.Helper()
	entry, _ := entryOf(t, pool, key, role)
	return entry
}
