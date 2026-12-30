package core

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func (s *Server) resolveAnchor(ctx context.Context, tx pgx.Tx, owner Owner, input *model.AnchorInput, kind docs.MarkKind, rowID string, actor model.Actor) (*model.Anchor, string, error) {
	if input == nil {
		return nil, "", nil
	}
	artifact, err := s.anchorDocument(ctx, tx, owner, input)
	if err != nil {
		return nil, "", err
	}
	mutation := GoingMutation(ctx)
	if mutation != nil && kind == docs.MarkSuggestion {
		if input.Quote == nil {
			return nil, "", ErrGoingMutation
		}
		ctx, err = mutation.guardDocument(ctx, artifact)
		if err != nil {
			return nil, "", err
		}
	}

	anchor := model.Anchor{ArtifactID: artifact.ID}
	var anchored docs.Anchored
	if input.Quote != nil {
		anchor.MarkID = rowID
		anchored, err = s.Deps.Docs.MarkQuote(ctx, artifact.ID, docs.MarkSpec{
			Kind: kind,
			ID:   rowID,
			By:   actor,
		}, *input.Quote, input.Occurrence)
		if err != nil {
			return nil, "", err
		}
	} else {
		anchor.MarkID = *input.MarkID
		anchored, err = s.Deps.Docs.VerifyMark(ctx, artifact.ID, kind, anchor.MarkID)
		if err != nil {
			return nil, "", err
		}
		if err := s.Deps.Docs.JoinWrite(ctx, artifact.ID); err != nil {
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
	left.Quote, left.Orphaned, left.BlockID = refreshed.Quote, refreshed.Orphaned, refreshed.BlockID
	return &left
}

func (s *Server) anchorDocument(ctx context.Context, q Queryer, owner Owner, input *model.AnchorInput) (model.Artifact, error) {
	artifactRef := strings.TrimSpace(input.Artifact)
	if artifactRef == "" {
		return model.Artifact{}, InputErrorf("anchor.artifact", apicode.InvalidAnchor, "anchor artifact is required")
	}
	quotePath := input.Quote != nil && input.MarkID == nil
	markPath := input.Quote == nil && input.MarkID != nil && input.Occurrence == nil
	if !quotePath && !markPath {
		refusal := Errorf(apicode.InvalidAnchor, "anchor must provide quote with optional occurrence or mark_id")
		if input.Quote == nil && input.MarkID == nil {
			refusal.Input = "anchor.quote"
		}
		return model.Artifact{}, refusal
	}
	if input.Quote != nil && *input.Quote == "" {
		return model.Artifact{}, Errorf(apicode.InvalidAnchor, "anchor quote must not be empty")
	}
	if input.MarkID != nil && strings.TrimSpace(*input.MarkID) == "" {
		return model.Artifact{}, Errorf(apicode.InvalidAnchor, "anchor mark_id must not be empty")
	}
	artifact, err := s.LoadAnchorArtifact(ctx, q, owner, artifactRef)
	if err != nil {
		return model.Artifact{}, err
	}
	if artifact.Kind != "doc" {
		return model.Artifact{}, Errorf(apicode.NotDocument, "anchors require a document artifact")
	}
	return artifact, nil
}

func (s *Server) LoadAnchorArtifact(ctx context.Context, q Queryer, owner Owner, artifactRef string) (model.Artifact, error) {
	return LiveArtifact(s.ReadAnchorArtifact(ctx, q, owner, artifactRef))
}

func (s *Server) ReadAnchorArtifact(ctx context.Context, q Queryer, owner Owner, artifactRef string) (model.Artifact, error) {
	if owner.IssueKey != nil {
		return docs.ScanArtifact(q.QueryRow(ctx, `
			select `+docs.ArtifactColumns+`
			from artifacts`+docs.ArtifactDeletionJoin+`
			where issue_key = $1 and (id::text = $2 or slug = $2)
		`, *owner.IssueKey, artifactRef))
	}
	if owner.ArtifactID == nil {
		return model.Artifact{}, Errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
	}
	artifact, err := docs.ScanArtifact(q.QueryRow(ctx, `
		select `+docs.ArtifactColumns+`
		from artifacts`+docs.ArtifactDeletionJoin+`
		where id = $1 and issue_key is null
	`, *owner.ArtifactID))
	if err != nil {
		return model.Artifact{}, err
	}
	if artifactRef != artifact.ID && artifactRef != artifact.Slug {
		return model.Artifact{}, Errorf(apicode.InvalidAnchor, "anchor must target this document")
	}
	return artifact, nil
}

func (s *Server) AnchorBlock(ctx context.Context, anchor *model.Anchor) (model.AnchorPosition, error) {
	if anchor == nil || anchor.BlockID == nil || *anchor.BlockID == "" {
		return model.AnchorPosition{}, nil
	}
	path, err := s.Deps.Docs.BlockPath(docs.WithoutRecoveryWait(ctx), anchor.ArtifactID, *anchor.BlockID)
	if err == nil {
		return model.AnchorPosition{AnchorBlock: &path}, nil
	}
	code, documentError := DocumentErrorCode(err)
	switch {
	case ctx.Err() != nil:
		return model.AnchorPosition{}, ctx.Err()
	case documentError && code == apicode.DocServiceUnavailable:
	case errors.Is(err, pmdoc.ErrTargetNotFound):
		return model.AnchorPosition{}, nil
	case documentError:
	default:
		code = apicode.InternalError
	}
	slog.Warn("dispatch: answer a comment or ask read without its anchor's block position",
		"artifact", anchor.ArtifactID, "block", *anchor.BlockID, "anchor_block_error", code.V1Name(), "error", docs.LoggedError(err))
	return model.AnchorPosition{AnchorBlockError: code.V1Name()}, nil
}
