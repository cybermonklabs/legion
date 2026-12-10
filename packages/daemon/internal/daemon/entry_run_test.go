package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// seedEntryRun records entry, raised at raisedAt (now where it is zero), as the entry role of
// issue stands on, on the run whose start raised it (recordtest.SeedEntry), in a transaction of
// its own, and answers that run. A phase worker's entry is its run's: its phases row holds none
// (record.Store.PutPhase).
func seedEntryRun(t *testing.T, pool store.TxPool, issue string, role claim.Role, entry record.RunEntry, raisedAt time.Time) record.Run {
	t.Helper()
	var run record.Run
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		run, err = recordtest.SeedEntry(ctx, tx, record.NewStore(), issue, role, entry, raisedAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return run
}

// roleEntryRun is the run whose start raised the entry role of issue stands on now
// (record.RoleEntryRun, over record.Store.EntryRuns), whatever its mark, and the zero Run where
// role's runs raised none: where a phase worker's entry, its task, the task it was given, the move
// that raised it and the moment it was raised are read (record.RunEntry, record.Run.StartedAt).
func roleEntryRun(t *testing.T, pool store.TxPool, issue string, role claim.Role) record.Run {
	t.Helper()
	var run record.Run
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		runs, err := record.NewStore().EntryRuns(ctx, tx, []string{issue})
		run, _ = record.RoleEntryRun(runs, issue, role)
		return err
	}); err != nil {
		t.Fatalf("read the entry runs of %s: %v", issue, err)
	}
	return run
}

// restartRun ends run and starts its place under token, preserving its record under the new run's
// identity, with entry raised at at (now after the end where at is zero).
func restartRun(ctx context.Context, tx pgx.Tx, records record.Store, run record.Run, token claim.Token, entry record.RunEntry, at time.Time) (record.Run, error) {
	if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
		return record.Run{}, err
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	return records.StartRun(ctx, tx, run.Ref.Task(), run.Ref.Place().TaskPlace(),
		record.RunStart{Claim: token, StartedAt: at, Entry: entry, Record: func(ref record.StepRef) record.StepRecord {
			kept := run.Kept
			kept.ID = workflow.StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts())
			kept.Agent, kept.StartedAt = string(token), &at
			return kept
		}})
}

// roleRowNowTx reads issue's role row now and the entry runs that select it, in tx.
func roleRowNowTx(ctx context.Context, tx pgx.Tx, records record.Store, issue string, role claim.Role) (record.PhaseRow, []record.Run, error) {
	rows, err := records.Phases(ctx, tx, issue)
	if err != nil {
		return record.PhaseRow{}, nil, err
	}
	runs, err := records.EntryRuns(ctx, tx, []string{issue})
	if err != nil {
		return record.PhaseRow{}, nil, err
	}
	return record.RoleRowNow(rows, runs, issue, role), runs, nil
}
