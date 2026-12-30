package daemon

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// applyRootParentEdit applies an edit of the Dispatch parent of an open recorded root that is no
// lifecycle event: it moves the root to no parked status or todo and keeps its legion label, so no
// lifecycle path applies it. The regular consumer applied this event as a Dispatch issue fact, and
// the issue worker that now takes the project's issue notifications applies it the same way: the
// record names the new parent, and the workflow tells a root that ran under a live tree that it
// stays its own tree (workflow.Engine.tellReparented). A child's parent edit stays out: Dispatch's
// task bindings, not its raw parent, place a child.
func (q *taskIssueQueue) applyRootParentEdit(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
	w := q.work
	if hint.Kind != "issue.updated" || !hint.ParentChanged || hint.Lifecycle || !snapshot.Open || !claim.KeyOfProject(w.dispatchProject, hint.Issue) {
		return nil
	}
	recorded, err := w.recordOf(ctx, hint.Issue)
	if err != nil || recorded == nil || recorded.Status == record.DoneStatus || !claim.IsTreeRoot(recorded.Key, recorded.Tree) {
		return err
	}
	fact, err := intake.ReadTaskIssueFact(ctx, w.dispatch.IssueEvent, hint)
	if err != nil {
		return err
	}
	issue, ok := fact.(intake.DispatchIssue)
	if !ok || issue.Status == record.DoneStatus {
		return nil
	}
	if issue, err = w.prepareRepository(ctx, issue); err != nil {
		return err
	}
	_, err = intake.ApplyFact(ctx, w.pool, "dispatch", intake.DispatchEventID(hint.Event), issue, w.consumerHandlers()...)
	return err
}
