package api

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

func (s *server) askUses() *asking.Asks {
	return &asking.Asks{
		Docs: s.deps.Docs, Reads: s.askReads(), Questions: s.questionSources(), Events: s.deps.Events, Origins: s.deps.Origins, Server: askServer{s},
	}
}

type askServer struct{ *server }

func (s askServer) Begin(ctx context.Context) (pgx.Tx, error) { return s.begin(ctx) }

func (s askServer) HoldOwner(ctx context.Context, tx pgx.Tx, owner asking.Owner) (store.OwnerLock, *string, error) {
	return holdOwnerForWrite(ctx, tx, ownerOf(owner.IssueKey, owner.ArtifactID), refusedWhenClosed)
}

func (s askServer) HoldAsk(ctx context.Context, tx pgx.Tx, askID string, write asking.AskWrite) (store.OwnerLock, error) {
	facts, err := asks.FactsUnchecked(ctx, tx, askID)
	if err != nil {
		return store.OwnerLock{}, err
	}
	if write == asking.ToFollow {
		return store.HoldOwner(ctx, tx, facts.Owner())
	}
	owner := ownerOf(facts.IssueKey, facts.ArtifactID)
	if !facts.Opened {
		return store.OwnerLock{}, fmt.Errorf("ask %q has no event", facts.ID)
	}
	if write == asking.ToRewordInRun {
		lock, _, _, err := holdOwner(ctx, tx, owner, refusesDeleted)
		return lock, err
	}
	if write == asking.ToReword && facts.BlockArtifactID != nil {
		s.pauseContentWrite(ctx, *facts.BlockArtifactID)
	}
	lock, _, err := holdOwnerForWrite(ctx, tx, owner, refusedWhenClosed)
	return lock, err
}

func (s askServer) RefuseDeleted(document *asks.Document) error {
	switch {
	case document == nil:
		return nil
	case !document.Found:
		return errorf(apicode.ArtifactNotFound, "artifact not found")
	}
	artifact := model.Artifact{Slug: *document.Slug, Name: *document.Name}
	var err error
	if artifact.DeletedAt, artifact.DeletedBy, err = model.DeletedPostMark(document.DeletedAt, document.DeletedBy); err != nil {
		return fmt.Errorf("decode the actor that deleted the artifact: %w", err)
	}
	return artifactDeletedError(artifact)
}

func (s askServer) RefuseDeletedScope(ctx context.Context, tx pgx.Tx, ask asks.Ask) error {
	return refuseDeletedAskDocument(ctx, tx, refs.AskScopeOf(ask, ""))
}

func (s askServer) Quote(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, owner asking.Owner, quote *model.AnchorInput, askID string, who model.Actor,
) (asking.Quoted, error) {
	quoting := ownerOf(owner.IssueKey, owner.ArtifactID)
	anchor, name, written, err := s.resolveAnchor(ctx, tx, quoting, quote, docs.MarkAsk, askID, who)
	if err != nil {
		return asking.Quoted{}, err
	}
	quoted := asking.Quoted{Anchor: anchor}
	if written != nil {
		quoted.VersionEvent = func() (*model.Event, error) {
			return s.commitArtifactVersionEvent(ledger, quoting, who, anchor.ArtifactID, name, *written, nil)
		}
	}
	return quoted, nil
}

func (s askServer) Mention(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, write threads.Write, people []string, named *[]string) error {
	return queuePersonMentions(ctx, tx, ledger, write, people, nil, named)
}

func (s askServer) ReviewRequested(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, request asks.Ask, answer model.AskAnswer, who model.Actor,
) ([]*model.Event, error) {
	state, reason, err := asking.ReviewOf(answer.Selected, answer.Text)
	if err != nil {
		return nil, err
	}
	artifact, err := s.loadArtifact(ctx, tx, request.Approval.ArtifactID)
	if err != nil {
		return nil, err
	}
	lead := request.Approval.Document(artifact.ID)
	if lead == nil {
		return nil, fmt.Errorf("the approval request %s names no entry for the document %s it was opened on", request.ID, artifact.ID)
	}
	_, reviews, err := s.queueApprovalReviews(ctx, tx, ledger, artifact, request.Approval, *lead, state, who, reason, &request.ID)
	return reviews, err
}

func (s askServer) RestoreRefusal(ctx context.Context, tx pgx.Tx, askID string, documents []model.AskApprovalDocument) (string, error) {
	form, err := s.deps.SpecForm.specFormOf(ctx, tx, documents, specform.ActRestore)
	if err != nil {
		return "", err
	}
	refusal := form.refusal(specform.ActRestore)
	if refusal == nil {
		return "", nil
	}
	told, err := refusal.heldToAskReaders(ctx, tx, askID)
	if err != nil {
		return "", err
	}
	return told.Error(), nil
}

func (s askServer) Advise(ctx context.Context, tx pgx.Tx, issue string, who model.Actor, askID, status string) *displaymodel.WriteAdvice {
	return s.writeAdvice(ctx, tx, routeName(ctx), issue, who, adviceAsks{excluded: []string{askID}}, status, "ask.opened", true)
}

func (s askServer) Replies(ctx context.Context, tx pgx.Tx, who model.Actor, of asking.ThreadsOf) (map[string][]model.Comment, error) {
	var q queryer = s.deps.Store.Pool
	if tx != nil {
		q = tx
	}
	replies, err := s.loadInboxAskReplyChains(ctx, q, who, of.IDs)
	if err != nil || of.Places == nil {
		return replies, err
	}
	var listed []model.Comment
	var at []string
	for _, id := range of.IDs {
		place := asof.ElementsOf(of.Places[id] + "/replies")
		for index, reply := range replies[id] {
			listed, at = append(listed, reply), append(at, place(index))
		}
	}
	_, err = s.commentsAtTheCut(ctx, listed, func(index int) string { return at[index] }, of.Trees)
	return replies, err
}

func (s askServer) Reach(ctx context.Context) func(*displaymodel.AskReach) {
	return s.askRouteReachReader(ctx)
}
