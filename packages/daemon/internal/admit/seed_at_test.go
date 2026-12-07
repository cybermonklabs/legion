package admit

import (
	"context"
	"fmt"
	"io"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// seedIssueAt seeds issue standing at at in tx, through records (recordtest.SeedAt), and holds the
// workflow's one writer to it (writesAsSeeded): the one seed of an issue at a phase in this
// package's tests (seedPut, putIssue, seedSlottedInPhase).
func seedIssueAt(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, at phase.Phase) (record.Issue, error) {
	seeded, err := recordtest.SeedAt(ctx, tx, records, issue, at)
	if err != nil {
		return record.Issue{}, err
	}
	return seeded, writesAsSeeded(ctx, tx, records, seeded)
}

// seedPut is seedIssueAt at issue's own Phase, in the caller's transaction, for a seed that
// writes the issue beside other rows: a test that writes the issue's plan rows writes them first,
// so the seed places its issue in them.
func seedPut(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue) error {
	_, err := seedIssueAt(ctx, tx, records, issue, issue.Phase)
	return err
}

// writesAsSeeded writes seeded again through the workflow's one writer (workflow.Engine.WriteIssue),
// which writes the copy of its phase and its hold where the one function of where an issue stands
// puts it (record.Store.PutStanding), and refuses a seed that function puts at another phase or
// hold than the seed wrote: a state the workflow cannot write is no state a test seeds.
func writesAsSeeded(ctx context.Context, tx pgx.Tx, records record.Store, seeded record.Issue) error {
	engine := workflow.New(records, workflow.Config{Project: seeded.Project}, slog.New(slog.NewTextHandler(io.Discard, nil)))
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
