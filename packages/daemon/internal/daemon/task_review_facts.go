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

func (q *taskIssueQueue) applyReviewFact(ctx context.Context, hint intake.IssueHint) error {
	w := q.work
	if !slices.Contains(reviewEventKinds, hint.Kind) || !claim.KeyOfProject(w.dispatchProject, hint.Issue) {
		return nil
	}
	fact, err := intake.ReadTaskIssueFact(ctx, w.dispatch.IssueEvent, hint)
	if err != nil || fact == nil {
		return err
	}
	if request, err := w.ofRequest(ctx, fact); err != nil || !request {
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

func (w *workflowRuntime) ofRequest(ctx context.Context, fact intake.Fact) (bool, error) {
	var key, ask, kind string
	switch fact := fact.(type) {
	case intake.DispatchAskOpened:
		key, ask, kind = fact.Key, fact.Ask, fact.Kind
	case intake.DispatchAskRestored:
		key, ask, kind = fact.Key, fact.Ask, fact.Kind
	case intake.DispatchAskClosed:
		key, ask, kind = fact.Key, fact.Ask, fact.Kind
	case intake.DispatchAskReply:
		key, ask, kind = fact.Key, fact.Ask, fact.Kind
	default:
		return true, nil
	}
	if kind != "" {
		return kind == record.AskApproval, nil
	}
	return store.ReadOnly(ctx, w.pool, "read the kind of ask "+ask+" of "+key, func(ctx context.Context, tx pgx.Tx) (bool, error) {
		row, err := w.records.RootAsk(ctx, tx, key, ask)
		return row != nil && row.Kind == record.AskApproval, err
	})
}
