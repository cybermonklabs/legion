package core

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
		Docs: s.Deps.Docs, Reads: s.AskReads(), Questions: s.questionSources(), Events: s.Deps.Events, Origins: s.Deps.Origins, Server: askServer{s},
	}
}

type askServer struct {
	*Server `dispatch:"private"`
}

func (s askServer) HoldOwner(ctx context.Context, tx pgx.Tx, owner asking.Owner) (store.OwnerLock, *string, error) {
	return HoldOwnerForWrite(ctx, tx, OwnerOf(owner.IssueKey, owner.ArtifactID), RefusedWhenClosed)
}

func (s askServer) HoldAsk(ctx context.Context, tx pgx.Tx, askID string, write asking.AskWrite) (store.OwnerLock, error) {
	facts, err := asks.FactsUnchecked(ctx, tx, askID)
	if err != nil {
		return store.OwnerLock{}, err
	}
	if write == asking.ToFollow {
		return store.HoldOwner(ctx, tx, facts.Owner())
	}
	owner := OwnerOf(facts.IssueKey, facts.ArtifactID)
	if !facts.Opened {
		return store.OwnerLock{}, fmt.Errorf("ask %q has no event", facts.ID)
	}
	if write == asking.ToStartRun || write == asking.ToRewordInRun {
		lock, _, _, err := HoldOwner(ctx, tx, owner, RefusesDeleted)
		if err != nil || write == asking.ToStartRun {
			return lock, err
		}
		return lock, claimAskBlock(tx, facts)
	}
	if write == asking.ToReword && facts.BlockArtifactID != nil {
		s.PauseContentWrite(ctx, *facts.BlockArtifactID)
	}
	lock, _, err := HoldOwnerForWrite(ctx, tx, owner, RefusedWhenClosed)
	if err != nil || write == asking.ToHandOn {
		return lock, err
	}
	return lock, claimAskBlock(tx, facts)
}

func claimAskBlock(tx pgx.Tx, facts asks.Facts) error {
	if facts.BlockArtifactID == nil {
		return nil
	}
	return store.ClaimDocument(tx, facts.Owner(), *facts.BlockArtifactID)
}

func (s askServer) ClaimQuoted(ctx context.Context, tx pgx.Tx, owner asking.Owner, quote *model.AnchorInput) error {
	return s.claimAnchorDocument(ctx, tx, OwnerOf(owner.IssueKey, owner.ArtifactID), quote)
}

func (s askServer) Comparisons(id string) *compare.Comparisons { return s.askComparisons(id) }

func (s askServer) PlaceUnder(ctx context.Context, tx pgx.Tx, issue string, under asking.Under, askID string, at time.Time) (*asks.Under, error) {
	return placeAskUnder(ctx, tx, issue, under, askID, at)
}

func placeAskUnder(ctx context.Context, q store.Queryer, issue string, under asking.Under, askID string, at time.Time) (*asks.Under, error) {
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
		return Errorf(apicode.ArtifactNotFound, "artifact not found")
	}
	artifact := model.Artifact{Slug: *document.Slug, Name: *document.Name}
	var err error
	if artifact.DeletedAt, artifact.DeletedBy, err = model.DeletedPostMark(document.DeletedAt, document.DeletedBy); err != nil {
		return fmt.Errorf("decode the actor that deleted the artifact: %w", err)
	}
	return ArtifactDeletedError(artifact)
}

func (s askServer) RefuseDeletedScope(ctx context.Context, tx pgx.Tx, ask asks.Ask) error {
	return RefuseDeletedAskDocument(ctx, tx, refs.AskScopeOf(ask.Wire(), ""))
}

func (s askServer) Quote(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, owner asking.Owner, quote *model.AnchorInput, askID string, who model.Actor,
) (asking.Quoted, error) {
	quoting := OwnerOf(owner.IssueKey, owner.ArtifactID)
	before, name, err := s.resolveAnchor(ctx, tx, quoting, quote, docs.MarkAsk, askID, who)
	if err != nil || before == nil {
		return asking.Quoted{}, err
	}
	ledger.RegisterPendingAnchor(docs.PendingAnchor{
		ID: askID, Kind: docs.MarkAsk, Anchor: *before, Open: true, Writes: docs.RefreshWritesNothing,
	})
	written, err := s.snapshotAnchor(ctx, before, who)
	if err != nil {
		return asking.Quoted{}, err
	}
	anchor := AnchorTheWriteLeft(ledger, askID, before)
	quoted := asking.Quoted{Anchor: anchor, AnchorBefore: before}
	if written != nil {
		quoted.VersionEvent = func() (*model.Event, error) {
			return s.CommitArtifactVersionEvent(ledger, quoting, who, anchor.ArtifactID, name, *written, nil)
		}
	}
	return quoted, nil
}

func (s askServer) Mention(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, write threads.Write, people []string, named *[]string) error {
	return queuePersonMentions(ctx, tx, ledger, write, people, nil, named)
}

// AskRecovery is what the answer to the opening of an ask holds beside the ask's row, kept for a
// repeat of the request. It names the ask's issue or document, so that the key takes its project.
type AskRecovery struct {
	AskID      string                    `json:"ask_id"`
	Issue      *PointIssue               `json:"issue,omitempty"`
	ArtifactID *string                   `json:"artifact_id,omitempty"`
	Under      string                    `json:"under,omitempty"`
	People     []string                  `json:"people,omitempty"`
	Advice     *displaymodel.WriteAdvice `json:"advice,omitempty"`
	Actor      *model.Actor              `json:"actor,omitempty"`
	Comparison *compare.Tied             `json:"comparison,omitempty"`
}

// Opened is the ask that the point keeps, with what its first answer held beside it.
func (p AskRecovery) Opened() asking.Written {
	return asking.Written{
		Ask: asks.Ask{ID: p.AskID}, People: p.People, Advice: p.Advice, Under: p.Under, Comparison: p.Comparison, Sent: p.Actor,
	}
}

func (s askServer) KeepOpened(ctx context.Context, b *store.WriteBatch, opened asking.Written) error {
	point := AskRecovery{
		AskID: opened.Ask.ID, Under: opened.Under, People: opened.People, Advice: opened.Advice, Comparison: opened.Comparison, Actor: opened.Sent,
	}
	if key := opened.Ask.IssueKey; key != nil {
		point.Issue = &PointIssue{Key: *key}
	} else {
		point.ArtifactID = opened.Ask.ArtifactID
	}
	return QueueRequestKeyRecovery(ctx, b, point)
}

func (s askServer) ReviewRequested(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, request asks.Ask, answer model.AskAnswer, who model.Actor,
) ([]*model.Event, error) {
	state, reason, err := asking.ReviewOf(answer.Selected, answer.Text)
	if err != nil {
		return nil, err
	}
	artifact, lead, err := s.RequestedDocument(ctx, tx, request)
	if err != nil {
		return nil, err
	}
	_, reviews, err := s.QueueApprovalReviews(ctx, tx, ledger, artifact, request.Approval, lead, state, who, reason, &request.ID)
	return reviews, err
}

// RequestedDocument is the document that an approval request was opened on, and the request's entry
// for it.
func (s *Server) RequestedDocument(ctx context.Context, q Queryer, request asks.Ask) (model.Artifact, model.AskApprovalDocument, error) {
	artifact, err := s.LoadArtifact(ctx, q, request.Approval.ArtifactID)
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
	return s.WriteAdvice(ctx, tx, RouteName(ctx), issue, who, adviceAsks{excluded: []string{askID}}, status, "ask.opened", true)
}
