package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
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
	switch review := fact.(type) {
	case intake.DispatchArtifact:
		fact, err = w.prepareArtifact(ctx, review)
	case intake.DispatchAskOpened:
		fact, err = w.prepareApprovalWithdrawal(ctx, review)
	}
	if err != nil {
		return err
	}
	_, err = intake.ApplyFact(ctx, w.pool, "dispatch", intake.DispatchEventID(hint.Event), fact, w.consumerHandlers()...)
	return err
}

func (w *workflowRuntime) prepareApprovalWithdrawal(ctx context.Context, fact intake.DispatchAskOpened) (intake.DispatchAskOpened, error) {
	for _, document := range fact.ApprovalWithdrawalDocuments() {
		reviews, err := w.dispatch.Reviews(ctx, document)
		if err != nil {
			var refused *dispatch.Error
			if errors.As(err, &refused) && refused.Status == http.StatusNotFound && refused.Code == dispatch.ArtifactNotFound {
				continue
			}
			return fact, fmt.Errorf("read Dispatch reviews of %s for the withdrawal on %s: %w", document, fact.Ask, err)
		}
		for _, review := range reviews {
			if review.CarriesVersion == nil || review.State != "approved" || !review.ByPerson() ||
				review.WithdrawnAt.IsZero() || !review.WithdrawnAt.Equal(fact.Mark.At) {
				continue
			}
			fact.WithdrawnCarries = append(fact.WithdrawnCarries, record.CarriedApprovalReview{
				Artifact: document, Version: review.Version, Actor: review.Actor.Name(), At: review.At,
			})
		}
	}
	return fact, nil
}
