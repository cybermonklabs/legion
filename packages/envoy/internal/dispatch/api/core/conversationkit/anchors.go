package conversationkit

import (
	"context"

	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) resolveAnchor(ctx context.Context, tx pgx.Tx, owner core.Owner, input *model.AnchorInput, kind docs.MarkKind, rowID string, actor model.Actor) (*model.Anchor, string, error) {
	if input == nil {
		return nil, "", nil
	}
	artifact, err := s.anchorDocument(ctx, tx, owner, input, kind)
	if err != nil {
		return nil, "", err
	}
	if input.SourceSnapshot != nil {
		snapshot, err := core.QuoteSnapshotBytes(*input.SourceSnapshot)
		if err != nil {
			return nil, "", err
		}
		return nil, "", s.Deps.Docs.VerifyQuoteSnapshot(ctx, artifact.ID, snapshot)
	}
	mutation := core.GoingMutation(ctx)
	if mutation != nil && kind == docs.MarkSuggestion {
		if input.Quote == nil {
			return nil, "", core.ErrGoingMutation
		}
		ctx, err = mutation.GuardDocument(ctx, artifact)
		if err != nil {
			return nil, "", err
		}
	}

	anchor := model.Anchor{ArtifactID: artifact.ID}
	var anchored docs.Anchored
	if input.Quote != nil || input.BlockRange != nil {
		anchor.MarkID = rowID
		var quote string
		if input.Quote != nil {
			quote = *input.Quote
		}
		anchored, err = s.Deps.Docs.MarkQuote(ctx, artifact.ID, docs.MarkSpec{
			Kind:       kind,
			ID:         rowID,
			By:         actor,
			BlockRange: input.BlockRange,
		}, quote, input.Occurrence)
		if err != nil {
			return nil, "", err
		}
	} else {
		anchor.MarkID = *input.MarkID
		if anchored, err = s.Deps.Docs.VerifyMark(ctx, artifact.ID, kind, anchor.MarkID); err != nil {
			return nil, "", err
		}
		anchored, err = s.Deps.Docs.JoinMark(ctx, artifact.ID, kind, anchor.MarkID, anchored)
		if err != nil {
			return nil, "", err
		}
	}
	anchor.Quote = anchored.Quote
	if anchored.BlockID != "" {
		anchor.BlockID = &anchored.BlockID
	}
	return &anchor, artifact.Name, nil
}

func (s *Server) snapshotAnchor(ctx context.Context, anchor *model.Anchor, actor model.Actor) (*docs.VersionResult, error) {
	if anchor == nil {
		return nil, nil
	}
	snapshot, err := s.Deps.Docs.SnapshotVersion(ctx, anchor.ArtifactID, actor)
	if err != nil {
		return nil, err
	}
	anchor.Version = snapshot.Version.Number
	if !snapshot.Wrote {
		return nil, nil
	}
	return &snapshot, nil
}

// AnchorTheWriteLeft returns the anchor that the ledger's document writes leave on the row id, or anchor itself when they moved none.
func AnchorTheWriteLeft(ledger *docs.Ledger, id string, anchor *model.Anchor) *model.Anchor {
	if ledger == nil || anchor == nil {
		return anchor
	}
	refreshed, moved := ledger.RefreshedAnchor(anchor.ArtifactID, id)
	if !moved {
		return anchor
	}
	left := *anchor
	left.Quote, left.Orphaned, left.BlockID, left.TornParts = refreshed.Quote, refreshed.Orphaned, refreshed.BlockID, refreshed.TornParts
	return &left
}

// PreflightAskAnchor checks the anchor of an ask on owner as opening the ask would, without marking
// the document.
func (s *Server) PreflightAskAnchor(ctx context.Context, q core.Queryer, owner core.Owner, input *model.AnchorInput, actor model.Actor) error {
	artifact, err := s.anchorDocument(ctx, q, owner, input, docs.MarkAsk)
	if err != nil {
		return err
	}
	if input.Quote != nil && artifact.Retired {
		return documentkit.ReadRetiredDocumentRefusal(ctx, q, artifact, artifact.Name)
	}
	if err := s.Deps.Docs.PreviewAskAnchor(ctx, artifact.ID, *input, actor); err != nil {
		return err
	}
	if artifact.Retired {
		return documentkit.ReadRetiredDocumentRefusal(ctx, q, artifact, artifact.Name)
	}
	return nil
}

func (s *Server) claimAnchorDocument(ctx context.Context, tx pgx.Tx, owner core.Owner, input *model.AnchorInput, kind docs.MarkKind) error {
	if input == nil {
		return nil
	}
	artifact, err := s.anchorDocument(ctx, tx, owner, input, kind)
	if refused := (*apicode.Refused)(nil); errors.As(err, &refused) || errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return core.ClaimDocument(tx, artifact)
}

func (s *Server) anchorDocument(ctx context.Context, q core.Queryer, owner core.Owner, input *model.AnchorInput, kind docs.MarkKind) (model.Artifact, error) {
	artifactRef := strings.TrimSpace(input.Artifact)
	if artifactRef == "" {
		return model.Artifact{}, core.InputErrorf("anchor.artifact", apicode.InvalidAnchor, "anchor artifact is required")
	}
	switch {
	case input.SourceSnapshot != nil:
		if input.Quote != nil || input.MarkID != nil || input.Occurrence != nil || input.BlockRange != nil || kind != docs.MarkComment || owner.ArtifactID == nil {
			return model.Artifact{}, core.InputErrorf("anchor.source_snapshot", apicode.InvalidAnchor, "anchor source_snapshot requires a project document comment without a mark")
		}
	case input.BlockRange != nil:
		block := input.BlockRange
		if input.Quote != nil || input.MarkID != nil || input.Occurrence != nil || kind != docs.MarkComment {
			return model.Artifact{}, core.InputErrorf("anchor.block_range", apicode.InvalidAnchor, "anchor block_range requires a comment without a separate quote or mark")
		}
		if strings.TrimSpace(block.BlockID) == "" || block.Quote == "" || block.From < 0 || block.To <= block.From {
			return model.Artifact{}, core.InputErrorf("anchor.block_range", apicode.InvalidAnchor, "anchor block_range requires a block_id, a nonempty quote and a valid range")
		}
	default:
		quotePath := input.Quote != nil && input.MarkID == nil
		markPath := input.Quote == nil && input.MarkID != nil && input.Occurrence == nil
		if !quotePath && !markPath {
			refusal := core.Errorf(apicode.InvalidAnchor, "anchor must provide quote with optional occurrence or mark_id")
			if input.Quote == nil && input.MarkID == nil {
				refusal.Input = "anchor.quote"
			}
			return model.Artifact{}, refusal
		}
		if input.Quote != nil && *input.Quote == "" {
			return model.Artifact{}, core.Errorf(apicode.InvalidAnchor, "anchor quote must not be empty")
		}
		if input.MarkID != nil && strings.TrimSpace(*input.MarkID) == "" {
			return model.Artifact{}, core.Errorf(apicode.InvalidAnchor, "anchor mark_id must not be empty")
		}
	}
	artifact, err := s.LoadAnchorArtifact(ctx, q, owner, artifactRef)
	if err != nil {
		return model.Artifact{}, err
	}
	if artifact.Kind != "doc" {
		return model.Artifact{}, core.Errorf(apicode.NotDocument, "anchors require a document artifact")
	}
	if input.SourceSnapshot != nil && artifact.SessionID != nil {
		return model.Artifact{}, core.InputErrorf("anchor.source_snapshot", apicode.InvalidAnchor, "anchor source_snapshot requires a project document comment without a mark")
	}
	return artifact, nil
}

func (s *Server) LoadAnchorArtifact(ctx context.Context, q core.Queryer, owner core.Owner, artifactRef string) (model.Artifact, error) {
	return core.LiveArtifact(s.ReadAnchorArtifact(ctx, q, owner, artifactRef))
}
