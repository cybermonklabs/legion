package delivery

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (g *GateReader) settleMergeInclusions(ctx context.Context, issue string) (bool, error) {
	ctx = g.S.Deps.WorkflowContext(store.WithBackgroundPass(ctx))
	for {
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
		unidentified := workflow.ImportsUnidentifiedPull()
		if err != nil || len(answers)+len(notices) == 0 && !unidentified {
			return open, err
		}
		recorded, err := g.recordMergeInclusions(ctx, issue, answers)
		if err != nil || recorded == 0 || !unidentified {
			return open, err
		}
	}
}

func (g *GateReader) recordMergeInclusions(ctx context.Context, issue string, answers map[workflowstore.MergeInclusion]bool) (recorded int, err error) {
	tx, err := g.S.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwners(ctx, tx, store.IssueOwner(issue)); err != nil {
		return 0, err
	}
	held, tasks, err := workflowstore.RecordMergeInclusions(ctx, tx, issue, answers)
	if err != nil {
		return 0, err
	}
	notices, err := issuekit.MergeWithoutReportNotices(ctx, tx, held)
	if err != nil || len(tasks)+len(notices) == 0 {
		return 0, err
	}
	told, err := legionkit.AppendTaskNotices(ctx, tx, g.S.Deps.Events, issue, legionkit.TaskWorkflowActor, notices)
	if err != nil {
		return 0, err
	}
	return len(tasks), g.publishTaskChanges(ctx, tx, held, tasks, told...)
}
