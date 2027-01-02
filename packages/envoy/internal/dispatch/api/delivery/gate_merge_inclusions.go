package delivery

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (g *GateReader) settleMergeInclusions(ctx context.Context, issue string) (open bool, err error) {
	ctx = g.S.Deps.WorkflowContext(store.WithBackgroundPass(ctx))
	snapshot, err := (&Server{Server: g.S}).ReadIssueWorkflow(ctx, issue)
	if err != nil {
		return false, err
	}
	if !snapshot.Open || !snapshot.Plan.TaskForm() {
		return false, nil
	}
	answers, open := issuekit.AskMergeInclusions(ctx, g.S.Deps, snapshot.TaskWorkflow)
	notices, err := issuekit.MergeWithoutReportNotices(ctx, g.S.Deps.Store.Pool, snapshot.TaskWorkflow)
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
