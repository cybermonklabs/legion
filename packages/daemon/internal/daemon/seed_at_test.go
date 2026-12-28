package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type seedOption func(*seedOptions)

type seedOptions struct{ unanswered bool }

func withNoDispatchAnswer() seedOption { return func(o *seedOptions) { o.unanswered = true } }

func seedIssueAt(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, at phase.Phase, opts ...seedOption) (record.Issue, error) {
	var o seedOptions
	for _, opt := range opts {
		opt(&o)
	}
	seeded, err := recordtest.SeedAt(ctx, tx, records, issue, at)
	if err != nil {
		return record.Issue{}, err
	}
	if err := writesAsSeeded(ctx, tx, records, seeded); err != nil || o.unanswered {
		return seeded, err
	}
	if answered, err := copyHoldsEligibility(ctx, tx); err != nil || !answered {
		return seeded, err
	}
	project := seeded.Project
	if project == "" {
		project = claim.ProjectOfKey(seeded.Key)
	}
	if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: seeded.Key, Project: project, Eligible: record.Carry(true)}); err != nil {
		return seeded, fmt.Errorf("give %s Dispatch's answer that it is eligible: %w", seeded.Key, err)
	}
	return seeded, nil
}

func copyHoldsEligibility(ctx context.Context, tx pgx.Tx) (bool, error) {
	var holds bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from pg_attribute
		where attrelid = to_regclass('dispatch_issues') and attname = 'eligible' and not attisdropped)`).Scan(&holds); err != nil {
		return false, fmt.Errorf("read whether the store's copy of Dispatch holds its eligible answer: %w", err)
	}
	return holds, nil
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
