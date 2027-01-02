package daemon

import (
	"context"
	"slices"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

var reviewEventKinds = []string{"ask.opened", "ask.answered", "ask.resolved", "ask.handed_back", "ask.edited",
	"comment.created", "comment.answered", "artifact.version", "artifact.approved", "artifact.changes_requested", "artifact.digest"}

func (q *taskIssueQueue) applyReviewFact(ctx context.Context, hint intake.IssueHint, readEvent taskIssueEventRead) error {
	w := q.work
	if !slices.Contains(reviewEventKinds, hint.Kind) || !claim.KeyOfProject(w.dispatchProject, hint.Issue) {
		return nil
	}
	fact, err := intake.ReadTaskIssueFact(ctx, readEvent, hint)
	if err != nil || fact == nil {
		return err
	}
	if artifact, ok := fact.(intake.DispatchArtifact); ok {
		if fact, err = w.prepareArtifact(ctx, artifact); err != nil {
			return err
		}
	}
	_, err = intake.ApplyFact(ctx, w.pool, "dispatch", intake.DispatchEventID(hint.Event), fact, w.consumerHandlers()...)
	return err
}
