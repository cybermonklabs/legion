package admit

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

func seedIssueAt(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, at phase.Phase) error {
	if err := seedIssueUnanswered(ctx, tx, records, issue, at); err != nil {
		return err
	}
	return answerEligible(ctx, tx, records, issue)
}

func seedIssueUnanswered(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, at phase.Phase) error {
	seeded, err := recordtest.SeedAt(ctx, tx, records, issue, at)
	if err != nil {
		return err
	}
	return writesAsSeeded(ctx, tx, records, seeded)
}

func answerEligible(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue) error {
	project := issue.Project
	if project == "" {
		project = claim.ProjectOfKey(issue.Key)
	}
	if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: issue.Key, Project: project, Eligible: record.Carry(true)}); err != nil {
		return fmt.Errorf("give %s Dispatch's answer that it is eligible: %w", issue.Key, err)
	}
	return nil
}

func seedPut(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue) error {
	return seedIssueAt(ctx, tx, records, issue, issue.Phase)
}

type seedOptions struct{ unanswered bool }

type seedOption func(*seedOptions)

func withNoDispatchAnswer() seedOption { return func(o *seedOptions) { o.unanswered = true } }

func seedWith(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, at phase.Phase, opts []seedOption) error {
	var o seedOptions
	for _, opt := range opts {
		opt(&o)
	}
	if o.unanswered {
		return seedIssueUnanswered(ctx, tx, records, issue, at)
	}
	return seedIssueAt(ctx, tx, records, issue, at)
}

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

func writesAsSeeded(ctx context.Context, tx pgx.Tx, records record.Store, seeded record.Issue) error {
	engine := workflow.New(records, workflow.Config{Project: seeded.Project}, silent(), workflowtest.Core)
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
