// Package daemontest seeds the record for a test above the workflow and holds the workflow's one
// writer to it: SeedAt writes an issue at a phase and fails where that writer puts it elsewhere,
// and WriteIssue writes an issue where its rows put it, so a test that moved its tasks with the
// store's own writes, or put them with recordtest.PutPlan, never names the phase. A test below the
// workflow, which cannot import it, seeds with recordtest.
package daemontest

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
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// SeedAt seeds issue standing at at in tx, through records (recordtest.SeedAt: a store scoped to a
// project, or one that marks the live records on commit, as well as the record's own), and holds
// the workflow's one writer to it (WriteAsSeeded).
func SeedAt(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, at phase.Phase) (record.Issue, error) {
	seeded, err := recordtest.SeedAt(ctx, tx, records, issue, at)
	if err != nil {
		return record.Issue{}, err
	}
	return seeded, WriteAsSeeded(ctx, tx, records, seeded)
}

// WriteAsSeeded writes seeded again through the workflow's one writer (workflow.Engine.WriteIssue),
// which writes the copy of its phase and its hold where the one function of where an issue stands
// puts it (record.Store.PutStanding), and refuses a seed that function puts at another phase or
// hold than the seed wrote: a state the workflow cannot write is no state a test seeds.
func WriteAsSeeded(ctx context.Context, tx pgx.Tx, records record.Store, seeded record.Issue) error {
	if err := engineOf(records, seeded).WriteIssue(ctx, tx, seeded); err != nil {
		return err
	}
	written, err := readBack(ctx, tx, records, seeded.Key)
	if err != nil {
		return err
	}
	held := (written.Hold == nil) == (seeded.Hold == nil) &&
		(written.Hold == nil || written.Hold.From == seeded.Hold.From && written.Hold.Reason == seeded.Hold.Reason)
	if written.Phase != seeded.Phase || !held {
		return fmt.Errorf("seed %s: its rows put it at %s with hold %+v, not at %s with hold %+v",
			seeded.Key, written.Phase, written.Hold, seeded.Phase, seeded.Hold)
	}
	return nil
}

// WriteIssue writes issue in tx, through records, where its rows and its own states put it, by the
// workflow's one writer (workflow.Engine.WriteIssue), whatever the copy of its phase names: the
// write of a test that moved the issue's tasks, or carried its plan, with the store's own moves.
func WriteIssue(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue) error {
	return engineOf(records, issue).WriteIssue(ctx, tx, issue)
}

// engineOf is the workflow of issue's project over records, logging nowhere: the one writer of an
// issue a seed writes through.
func engineOf(records record.Store, issue record.Issue) *workflow.Engine {
	return workflow.New(records, workflow.Config{Project: issue.Project}, slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
}

// readBack is the issue keyed key as records reads it in tx.
func readBack(ctx context.Context, tx pgx.Tx, records record.Store, key string) (record.Issue, error) {
	written, err := records.Issue(ctx, tx, key)
	if err != nil || written == nil {
		return record.Issue{}, fmt.Errorf("read %s after its seed: %v (recorded %t)", key, err, written != nil)
	}
	return *written, nil
}
