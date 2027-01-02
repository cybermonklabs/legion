package conversationkit

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asks/compare"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

func (s *Server) AskUses() *asking.Asks {
	return &asking.Asks{
		Docs: s.Deps.Docs, Reads: s.AskReads(), Questions: s.questionSources(), Events: s.Deps.Events, Origins: s.Deps.Origins, Server: askServer{s.Server},
	}
}

type askServer struct {
	*core.Server `dispatch:"private"`
}

func (s askServer) HoldOwner(ctx context.Context, tx pgx.Tx, owner asking.Owner) (store.OwnerLock, *string, error) {
	return core.HoldOwnerForWrite(ctx, tx, core.OwnerOf(owner.IssueKey, owner.ArtifactID), core.RefusedWhenClosed)
}

func (s askServer) HoldAsk(ctx context.Context, tx pgx.Tx, askID string, write asking.AskWrite) (store.OwnerLock, error) {
	facts, err := asks.FactsUnchecked(ctx, tx, askID)
	if err != nil {
		return store.OwnerLock{}, err
	}
	if write == asking.ToFollow {
		return store.HoldOwner(ctx, tx, facts.Owner())
	}
	owner := core.OwnerOf(facts.IssueKey, facts.ArtifactID)
	if !facts.Opened {
		return store.OwnerLock{}, fmt.Errorf("ask %q has no event", facts.ID)
	}
	if write == asking.ToStartRun || write == asking.ToRewordInRun {
		lock, _, _, err := core.HoldOwner(ctx, tx, owner, core.RefusesDeleted)
		if err != nil || write == asking.ToStartRun {
			return lock, err
		}
		return lock, core.ClaimAskBlock(tx, facts)
	}
	if write == asking.ToReword && facts.BlockArtifactID != nil {
		documentkit.Of(s.Server).PauseContentWrite(ctx, *facts.BlockArtifactID)
	}
	lock, _, err := core.HoldOwnerForWrite(ctx, tx, owner, core.RefusedWhenClosed)
	if err != nil || write == asking.ToHandOn {
		return lock, err
	}
	return lock, core.ClaimAskBlock(tx, facts)
}

func (s askServer) ClaimQuoted(ctx context.Context, tx pgx.Tx, owner asking.Owner, quote *model.AnchorInput) error {
	return Of(s.Server).claimAnchorDocument(ctx, tx, core.OwnerOf(owner.IssueKey, owner.ArtifactID), quote, docs.MarkAsk)
}

func (s *Server) RefuseAskQuote(ctx context.Context, q core.Queryer, owner core.Owner, quote *model.AnchorInput) error {
	if quote == nil {
		return nil
	}
	_, err := s.anchorDocument(ctx, q, owner, quote, docs.MarkAsk)
	return err
}

func (s askServer) Comparisons(id string) *compare.Comparisons {
	return Of(s.Server).askComparisons(id)
}

func (s askServer) PlaceUnder(ctx context.Context, tx pgx.Tx, issue string, under asking.Under, askID string, at time.Time) (*asks.Under, error) {
	return PlaceAskUnder(ctx, tx, issue, under, askID, at)
}

func PlaceAskUnder(ctx context.Context, q store.Queryer, issue string, under asking.Under, askID string, at time.Time) (*asks.Under, error) {
	responds, err := readRespondsTo(ctx, q, under.Reader, issue, under.RespondsTo, "the ask")
	if err != nil {
		return nil, err
	}
	address := under.Address
	if responds != nil && under.Address == "" {
		address = responds.parentAddress
	} else if err := responds.refuseUnder(address); err != nil {
		return nil, err
	}
	place, err := askUnderPlace(ctx, q, under.Reader, issue, &address)
	if err != nil || place == nil {
		return nil, err
	}
	rank, err := treePlaceKey(ctx, q, issue, address, under.After, responds, graphstore.KindAsk, askID, at)
	if err != nil {
		return nil, err
	}
	placed := &asks.Under{Kind: place.kind, ID: place.id, Address: place.ref, Rank: rank}
	if responds != nil {
		placed.RespondsKind, placed.RespondsID = responds.kind, responds.id
	}
	return placed, nil
}

func (s askServer) RefuseDeleted(document *asks.Document) error {
	switch {
	case document == nil:
		return nil
	case !document.Found:
		return core.Errorf(apicode.ArtifactNotFound, "artifact not found")
	}
	artifact := model.Artifact{Slug: *document.Slug, Name: *document.Name}
	var err error
	if artifact.DeletedAt, artifact.DeletedBy, err = model.DeletedPostMark(document.DeletedAt, document.DeletedBy); err != nil {
		return fmt.Errorf("decode the actor that deleted the artifact: %w", err)
	}
	return core.ArtifactDeletedError(artifact)
}

func (s askServer) RefuseDeletedScope(ctx context.Context, tx pgx.Tx, ask asks.Ask) error {
	return RefuseDeletedAskDocument(ctx, tx, refs.AskScopeOf(ask.Wire(), ""))
}

func (s askServer) Quote(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, owner asking.Owner, quote *model.AnchorInput, askID string, who model.Actor,
) (asking.Quoted, error) {
	quoting := core.OwnerOf(owner.IssueKey, owner.ArtifactID)
	before, name, err := Of(s.Server).resolveAnchor(ctx, tx, quoting, quote, docs.MarkAsk, askID, who)
	if err != nil || before == nil {
		return asking.Quoted{}, err
	}
	ledger.RegisterPendingAnchor(docs.PendingAnchor{
		ID: askID, Kind: docs.MarkAsk, Anchor: *before, Open: true, Writes: docs.RefreshWritesNothing,
	})
	written, err := Of(s.Server).snapshotAnchor(ctx, before, who)
	if err != nil {
		return asking.Quoted{}, err
	}
	anchor := AnchorTheWriteLeft(ledger, askID, before)
	quoted := asking.Quoted{Anchor: anchor, AnchorBefore: before}
	if written != nil {
		quoted.VersionEvent = func() (*model.Event, error) {
			return documentkit.Of(s.Server).CommitArtifactVersionEvent(ledger, quoting, who, anchor.ArtifactID, name, *written, nil)
		}
	}
	return quoted, nil
}

func (s askServer) Mention(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, write threads.Write, people []string, named *[]string) error {
	return queuePersonMentions(ctx, tx, ledger, write, people, nil, named)
}

// KeepOpenedAsk keeps an opened ask as the recovery point of the request whose handle it has.
func KeepOpenedAsk(recovery core.RecoveryHandle[core.AskRecovery]) asking.KeepOpened {
	return func(ctx context.Context, b *store.WriteBatch, opened asking.Written) error {
		point := core.AskRecovery{
			AskID: opened.Ask.ID, Under: opened.Under, People: opened.People, Advice: opened.Advice, Comparison: opened.Comparison, Actor: opened.Sent,
		}
		if key := opened.Ask.IssueKey; key != nil {
			point.Issue = &core.PointIssue{Key: *key}
		} else {
			point.ArtifactID = opened.Ask.ArtifactID
		}
		return recovery.Queue(ctx, b, point)
	}
}

func (s askServer) ReviewRequested(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, request asks.Ask, answer model.AskAnswer, who model.Actor,
) ([]*model.Event, error) {
	state, reason, err := asking.ReviewOf(answer.Selected, answer.Text)
	if err != nil {
		return nil, err
	}
	artifact, lead, err := Of(s.Server).RequestedDocument(ctx, tx, request)
	if err != nil {
		return nil, err
	}
	_, reviews, err := documentkit.Of(s.Server).QueueApprovalReviews(ctx, tx, ledger, artifact, request.Approval, lead, state, who, reason, &request.ID)
	return reviews, err
}

func (s askServer) ReviewUnasked(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, document model.Artifact, version int, state string, reason *string, who model.Actor,
) (*model.ArtifactReview, []*model.Event, error) {
	reviewed := model.AskApprovalDocument{ArtifactID: document.ID, Name: document.Name, Version: version}
	return documentkit.Of(s.Server).QueueApprovalReviews(ctx, tx, ledger, document, nil, reviewed, state, who, reason, nil)
}

// RequestedDocument is the document that an approval request was opened on, and the request's entry
// for it.
func (s *Server) RequestedDocument(ctx context.Context, q core.Queryer, request asks.Ask) (model.Artifact, model.AskApprovalDocument, error) {
	artifact, err := core.LoadArtifactRowByID(ctx, q, request.Approval.ArtifactID)
	if err != nil {
		return model.Artifact{}, model.AskApprovalDocument{}, err
	}
	entry := request.Approval.Document(artifact.ID)
	if entry == nil {
		return model.Artifact{}, model.AskApprovalDocument{}, fmt.Errorf("the approval request %s names no entry for the document %s it was opened on", request.ID, artifact.ID)
	}
	return artifact, *entry, nil
}

func (s askServer) RestoreRefusal(ctx context.Context, tx pgx.Tx, askID string, documents []model.AskApprovalDocument) (string, error) {
	form, err := s.Deps.SpecForm.SpecFormOf(ctx, tx, TermsUnheld(), documents, specform.ActRestore)
	if err != nil {
		return "", err
	}
	refusal := form.Refusal(specform.ActRestore)
	if refusal == nil {
		return "", nil
	}
	told, err := refusal.HeldToAskReaders(ctx, tx, askID)
	if err != nil {
		return "", err
	}
	return told.Error(), nil
}

func (s askServer) Advise(ctx context.Context, tx pgx.Tx, issue string, who model.Actor, askID, status string) *displaymodel.WriteAdvice {
	return documentkit.Of(s.Server).WriteAdvice(ctx, tx, core.RouteName(ctx), issue, who, documentkit.AdviceAsks{Excluded: []string{askID}}, status, "ask.opened", true)
}
