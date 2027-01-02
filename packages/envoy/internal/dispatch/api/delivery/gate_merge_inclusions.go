package delivery

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (g *GateReader) settleMergeInclusions(ctx context.Context, issue string) (open bool, err error) {
	ctx = g.S.Deps.WorkflowContext(store.WithBackgroundPass(ctx))
	var workflow *workflowstore.TaskWorkflow
	if err := g.S.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) (err error) {
		workflow, err = workflowstore.ReadTaskWorkflow(ctx, tx, issue)
		return err
	}); err != nil {
		return false, err
	}
	if !workflow.Open || !workflow.Plan.TaskForm() {
		return false, nil
	}
	answers, open := issuekit.AskMergeInclusions(ctx, g.S.Deps, workflow)
	notices, err := issuekit.MergeWithoutReportNotices(ctx, g.S.Deps.Store.Pool, workflow)
	if err != nil || len(answers)+len(notices) == 0 {
		return open, err
	}
	tx, err := g.S.Begin(ctx)
	if err != nil {
		return open, err
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwners(ctx, tx, store.IssueOwner(issue)); err != nil {
		return open, err
	}
	held, recorded, err := workflowstore.RecordMergeInclusions(ctx, tx, issue, answers)
	if err != nil {
		return open, err
	}
	notices, err = issuekit.MergeWithoutReportNotices(ctx, tx, held)
	if err != nil || len(recorded)+len(notices) == 0 {
		return open, err
	}
	told, err := legionkit.AppendTaskNotices(ctx, tx, g.S.Deps.Events, issue, legionkit.TaskWorkflowActor, notices)
	if err != nil {
		return open, err
	}
	return open, g.publishTaskChanges(ctx, tx, held, recorded, told...)
}
