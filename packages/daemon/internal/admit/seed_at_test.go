package admit

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// seedIssueAt seeds issue standing at at in tx, through records (recordtest.SeedAt), and holds the
// workflow's one writer to it (writesAsSeeded): the one seed of an issue at a phase in this
// package's tests (seedPut, putIssue, seedSlottedInPhase).
func seedIssueAt(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, at phase.Phase) error {
	seeded, err := recordtest.SeedAt(ctx, tx, records, issue, at)
	if err != nil {
		return err
	}
	return writesAsSeeded(ctx, tx, records, seeded)
}

// seedStoppedAt seeds issue with the one task of its plan stopped at the place of at, as its
// owner's stop leaves it (recordtest.SeedStoppedAt), held to the workflow's one writer as
// seedIssueAt is, and answers the issue as the record reads it back.
func seedStoppedAt(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, at phase.Phase) (record.Issue, error) {
	seeded, err := recordtest.SeedStoppedAt(ctx, tx, records, issue, at)
	if err != nil {
		return record.Issue{}, err
	}
	return seeded, writesAsSeeded(ctx, tx, records, seeded)
}

// seedStopped is seedStoppedAt in a transaction of its own on pool, and fails t where it refuses.
func seedStopped(t *testing.T, pool *pgxpool.Pool, issue record.Issue, at phase.Phase) record.Issue {
	t.Helper()
	var seeded record.Issue
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if seeded, err = seedStoppedAt(context.Background(), tx, record.NewStore(), issue, at); err != nil {
			t.Fatalf("seed %s stopped at %s: %v", issue.Key, at, err)
		}
	})
	return seeded
}

// seedPut is seedIssueAt at issue's own Phase, in the caller's transaction, for a seed that
// writes the issue beside other rows: a test that writes the issue's plan rows writes them first,
// so the seed places its issue in them.
func seedPut(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue) error {
	return seedIssueAt(ctx, tx, records, issue, issue.Phase)
}

// replaceSeededPlan replaces, in tx, the default plan the seed of key wrote at version's
// generation with version, tasks and steps, the steps' agents named as a registration names them
// (record.NameAgents), and seeds key, as the record held it before the replacement, again at at
// on that plan (seedIssueAt).
func replaceSeededPlan(ctx context.Context, tx pgx.Tx, records record.Store, key string, version record.PlanVersion,
	tasks []record.PlanTask, steps []record.PlanStep, at phase.Phase,
) error {
	issue, err := records.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return fmt.Errorf("read %s before replacing its plan: %v (recorded %t)", key, err, issue != nil)
	}
	if err := records.DeletePlan(ctx, tx, key, version.Generation); err != nil {
		return fmt.Errorf("replace the default plan of %s: %w", key, err)
	}
	if err := records.PutPlan(ctx, tx, version, tasks, record.NameAgents(nil, nil, nil, steps)); err != nil {
		return fmt.Errorf("put the plan of %s: %w", key, err)
	}
	return seedIssueAt(ctx, tx, records, *issue, at)
}

// writesAsSeeded writes seeded again through the workflow's one writer (workflow.Engine.WriteIssue),
// which writes the copy of its phase and its hold where the one function of where an issue stands
// puts it (record.Store.PutStanding), and refuses a seed that function puts at another phase or
// hold than the seed wrote: a state the workflow cannot write is no state a test seeds.
func writesAsSeeded(ctx context.Context, tx pgx.Tx, records record.Store, seeded record.Issue) error {
	engine := workflow.New(records, workflow.Config{Project: seeded.Project}, silent())
	if err := engine.WriteIssue(ctx, tx, seeded); err != nil {
		return err
	}
	written, err := records.Issue(ctx, tx, seeded.Key)
	if err != nil || written == nil {
		return fmt.Errorf("read %s after the workflow's write of its seed: %v (recorded %t)", seeded.Key, err, written != nil)
	}
	held := (written.Hold == nil) == (seeded.Hold == nil) &&
		(written.Hold == nil || written.Hold.From == seeded.Hold.From && written.Hold.Reason == seeded.Hold.Reason)
	if written.Phase != seeded.Phase || !held {
		return fmt.Errorf("seed %s: its rows put it at %s with hold %+v, not at %s with hold %+v",
			seeded.Key, written.Phase, written.Hold, seeded.Phase, seeded.Hold)
	}
	return nil
}
