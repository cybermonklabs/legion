package daemon

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// applyRootParent applies an event that sets a recorded root under another issue, or takes it from
// under one. Such a root stays a tree of its own, so neither its admission nor a task of the other
// issue takes the change: this event alone records the parent and tells both trees. An event that
// also stops or resumes the issue is applied with that change (applyLifecycle).
func (q *taskIssueQueue) applyRootParent(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
	w := q.work
	if !hint.Parent || hint.Lifecycle || !snapshot.Open || !claim.KeyOfProject(w.dispatchProject, hint.Issue) {
		return nil
	}
	recorded, err := w.recordOf(ctx, hint.Issue)
	if err != nil || recorded == nil || !claim.IsTreeRoot(recorded.Key, recorded.Tree) {
		return err
	}
	fact, err := intake.ReadTaskIssueFact(ctx, w.dispatch.IssueEvent, hint)
	if err != nil {
		return err
	}
	issue, ok := fact.(intake.DispatchIssue)
	if !ok {
		return fmt.Errorf("Dispatch event %d of %s carries no issue", hint.Event, hint.Issue)
	}
	_, err = intake.ApplyFact(ctx, w.pool, "dispatch", intake.DispatchEventID(hint.Event), issue, q.lifecycleHandlers...)
	return err
}
