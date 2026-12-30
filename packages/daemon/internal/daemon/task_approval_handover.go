package daemon

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

func (q *taskIssueQueue) applyApprovalHandover(ctx context.Context, hint intake.IssueHint, readEvent taskIssueEventRead) error {
	w := q.work
	if hint.Kind != "artifact.approved" || !claim.KeyOfProject(w.dispatchProject, hint.Issue) {
		return nil
	}
	fact, err := intake.ReadTaskIssueFact(ctx, readEvent, hint)
	if err != nil {
		return err
	}
	approval, ok := fact.(intake.DispatchArtifact)
	if !ok || !approval.PersonApproval() {
		return nil
	}
	if approval, err = w.prepareArtifact(ctx, approval); err != nil || !approval.MayQueueHandover() {
		return err
	}
	_, err = intake.ApplyFact(ctx, w.pool, "dispatch", intake.DispatchEventID(hint.Event), approval, q.lifecycleHandlers...)
	return err
}
