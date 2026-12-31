package daemon

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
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
	if handed, err := w.handsQuestionToPerson(ctx, fact); err != nil || handed {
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

func (w *workflowRuntime) handsQuestionToPerson(ctx context.Context, fact intake.Fact) (bool, error) {
	switch fact := fact.(type) {
	case intake.DispatchAskOpened:
		return fact.Kind == record.AskQuestion && fact.AuthorSession != "", nil
	case intake.DispatchAskReply:
		if fact.WaitingOn != "human" || fact.Actor.Kind != "session" {
			return false, nil
		}
		if fact.Kind != "" {
			return fact.Kind == record.AskQuestion, nil
		}
		return store.ReadOnly(ctx, w.pool, "read the kind of ask "+fact.Ask+" of "+fact.Key, func(ctx context.Context, tx pgx.Tx) (bool, error) {
			row, err := w.records.RootAsk(ctx, tx, fact.Key, fact.Ask)
			return row != nil && row.Question(), err
		})
	}
	return false, nil
}
