package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func seedIssueAt(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, at phase.Phase) (record.Issue, error) {
	seeded, err := recordtest.SeedAt(ctx, tx, records, issue, at)
	if err != nil {
		return record.Issue{}, err
	}
	return seeded, writesAsSeeded(ctx, tx, records, seeded)
}

func writesAsSeeded(ctx context.Context, tx pgx.Tx, records record.Store, seeded record.Issue) error {
	engine := workflow.New(records, workflow.Config{Project: seeded.Project}, quietLogger(), workflowtest.Core)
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
