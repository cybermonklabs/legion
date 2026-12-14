package workflow

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// seedAt seeds issue standing at at in one transaction (recordtest.SeedAt), and holds the one
// function of where an issue stands to the copy the seed wrote (standsAsSeeded): the one seed of
// where an issue stands in this package's tests.
func seedAt(t *testing.T, pool *pgxpool.Pool, issue record.Issue, at phase.Phase) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		seeded, err := recordtest.SeedAt(t.Context(), tx, record.NewStore(), issue, at)
		if err != nil {
			return err
		}
		return standsAsSeeded(t.Context(), tx, seeded)
	})
}

// seedStopped seeds issue with the one task of its plan stopped at the place of at, as its owner's
// stop leaves it (recordtest.SeedStoppedAt), held to where the rows put it as seedAt is.
func seedStopped(t *testing.T, pool *pgxpool.Pool, issue record.Issue, at phase.Phase) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		seeded, err := recordtest.SeedStoppedAt(t.Context(), tx, record.NewStore(), issue, at)
		if err != nil {
			return err
		}
		return standsAsSeeded(t.Context(), tx, seeded)
	})
}

// standsAsSeeded refuses a seed whose rows the one function of where an issue stands
// (derivedStanding, over the plan of its generation) puts at another phase, or another hold, than
// the copy the seed wrote.
func standsAsSeeded(ctx context.Context, tx pgx.Tx, seeded record.Issue) error {
	stored, err := record.NewStore().Plan(ctx, tx, seeded.Key, seeded.Generation)
	if err != nil {
		return err
	}
	at, hold := derivedStanding(seeded, walksOf(seeded.Key, stored))
	if at != seeded.Phase || (hold == nil) != (seeded.Hold == nil) || hold != nil && (hold.From != seeded.Hold.From || hold.Reason != seeded.Hold.Reason) {
		return fmt.Errorf("seed %s at %s, hold %+v: its rows put it at %s, hold %+v", seeded.Key, seeded.Phase, seeded.Hold, at, hold)
	}
	return nil
}

// standAsRows writes the copy of key's phase and hold where the rows put it now (derivedStanding
// over the plan of its generation and its own states), through record.Store.PutStanding, as the
// workflow's write of a fact that changed those rows would: the last write of a seed helper that
// writes plan rows of its own after its issue, so the copy every reader of the record reads names
// where those rows put the issue, and never a phase the test named beside them. seedAt writes it
// for the rows it writes.
func standAsRows(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		issue, err := records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("stand %s where its rows put it: %v", key, err)
		}
		stored, err := records.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		at, hold := derivedStanding(*issue, walksOf(key, stored))
		return records.PutStanding(ctx, tx, *issue, record.PhaseCopy{Phase: at, Hold: hold})
	})
}

// A seeded run keeps the record id the workflow's end of that run writes (StepID), so the end of a
// run a test seeded, on its walk (endStep) or off it (endOffWalk, which writes the kept record),
// writes the record its start kept. recordtest cannot import the workflow, so it computes the id
// itself; this holds the two to one id, on each run of an issue seeded at testing: the planner's
// and the implementer's ended, and the tester's open.
func TestASeededRunKeepsTheRecordIDTheWorkflowWrites(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	seedAt(t, pool, root, phase.Testing)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		runs, err := record.NewStore().Runs(t.Context(), tx, []string{root.Key})
		if err != nil {
			return err
		}
		if len(runs) != 3 {
			return fmt.Errorf("the seed at testing wrote the runs %+v, want one of each of the three places to testing", runs)
		}
		for _, run := range runs {
			if want := StepID(root.Key, root.Generation, run.Ref.Place(), run.Ref.Starts()); run.Kept.ID != want {
				return fmt.Errorf("the seeded run at %+v keeps the record id %q, want the workflow's %q", run.Ref.Place(), run.Kept.ID, want)
			}
		}
		return nil
	})
}
