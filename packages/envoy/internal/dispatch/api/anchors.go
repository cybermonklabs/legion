package api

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

func (s *server) resolveAnchor(ctx context.Context, tx pgx.Tx, owner owner, input *model.AnchorInput, kind docs.MarkKind, rowID string, actor model.Actor) (*model.Anchor, string, *docs.VersionResult, error) {
	return s.resolveAnchorAtVersion(ctx, tx, owner, input, kind, rowID, actor, nil)
}

func (s *server) resolveAnchorAtVersion(ctx context.Context, tx pgx.Tx, owner owner, input *model.AnchorInput, kind docs.MarkKind, rowID string, actor model.Actor, held *model.AskExactDocument) (*model.Anchor, string, *docs.VersionResult, error) {
	if input == nil {
		return nil, "", nil, nil
	}
	artifactRef := strings.TrimSpace(input.Artifact)
	if artifactRef == "" {
		return nil, "", nil, errorf(apicode.InvalidAnchor, "anchor artifact is required")
	}
	quotePath := input.Quote != nil && input.MarkID == nil
	markPath := input.Quote == nil && input.MarkID != nil && input.Occurrence == nil
	if !quotePath && !markPath {
		return nil, "", nil, errorf(apicode.InvalidAnchor, "anchor must provide quote with optional occurrence or mark_id")
	}
	if input.Quote != nil && *input.Quote == "" {
		return nil, "", nil, errorf(apicode.InvalidAnchor, "anchor quote must not be empty")
	}
	if input.MarkID != nil && strings.TrimSpace(*input.MarkID) == "" {
		return nil, "", nil, errorf(apicode.InvalidAnchor, "anchor mark_id must not be empty")
	}
	artifact, err := s.loadAnchorArtifact(ctx, tx, owner, artifactRef)
	if err != nil {
		return nil, "", nil, err
	}
	if artifact.Kind != "doc" {
		return nil, "", nil, errorf(apicode.NotDocument, "anchors require a document artifact")
	}
	if held != nil && held.ArtifactID != artifact.ID {
		return nil, "", nil, errorf(apicode.InvalidAnchor, "an exact-edit ask can only anchor to its approved specification")
	}

	anchor := model.Anchor{ArtifactID: artifact.ID}
	var anchored docs.Anchored
	if input.Quote != nil {
		anchor.MarkID = rowID
		anchored, err = s.deps.Docs.MarkQuote(ctx, artifact.ID, docs.MarkSpec{
			Kind: kind,
			ID:   rowID,
			By:   actor,
		}, *input.Quote, input.Occurrence)
		if err != nil {
			return &anchor, artifact.Name, nil, err
		}
	} else {
		anchor.MarkID = *input.MarkID
		anchored, err = s.deps.Docs.VerifyMark(ctx, artifact.ID, kind, anchor.MarkID)
		if err != nil {
			return nil, "", nil, err
		}
		if err := s.deps.Docs.JoinWrite(ctx, artifact.ID); err != nil {
			return &anchor, artifact.Name, nil, err
		}
	}
	anchor.Quote = anchored.Quote
	if anchored.BlockID != "" {
		anchor.BlockID = &anchored.BlockID
	}
	if held != nil {
		if anchor.BlockID != nil {
			path, err := s.deps.Docs.BlockPath(ctx, artifact.ID, *anchor.BlockID)
			if err != nil {
				return nil, "", nil, err
			}
			if pmdoc.TypeWaitsOnPerson(path.Type) {
				return nil, "", nil, errorf(apicode.InvalidAnchor, "an exact-edit ask cannot anchor inside an ask block")
			}
			for _, ancestor := range path.Path {
				if pmdoc.TypeWaitsOnPerson(ancestor.Type) {
					return nil, "", nil, errorf(apicode.InvalidAnchor, "an exact-edit ask cannot anchor inside an ask block")
				}
			}
		}
		anchor.Version = held.Version
		return &anchor, artifact.Name, nil, nil
	}

	snapshot, err := s.deps.Docs.SnapshotVersion(ctx, artifact.ID, actor)
	if err != nil {
		return &anchor, artifact.Name, nil, err
	}
	anchor.Version = snapshot.Version.Number
	if snapshot.Wrote {
		return &anchor, artifact.Name, &snapshot, nil
	}
	return &anchor, artifact.Name, nil, nil
}

func (s *server) loadAnchorArtifact(ctx context.Context, tx pgx.Tx, owner owner, artifactRef string) (model.Artifact, error) {
	return liveArtifact(s.readAnchorArtifact(ctx, tx, owner, artifactRef))
}

func (s *server) readAnchorArtifact(ctx context.Context, q queryer, owner owner, artifactRef string) (model.Artifact, error) {
	if owner.IssueKey != nil {
		return docs.ScanArtifact(q.QueryRow(ctx, `
			select `+docs.ArtifactColumns+`
			from artifacts`+docs.ArtifactDeletionJoin+`
			where issue_key = $1 and (id::text = $2 or slug = $2)
		`, *owner.IssueKey, artifactRef))
	}
	if owner.ArtifactID == nil {
		return model.Artifact{}, errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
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
		return model.Artifact{}, errorf(apicode.InvalidAnchor, "anchor must target this document")
	}
	return artifact, nil
}

func (s *server) anchorBlock(ctx context.Context, anchor *model.Anchor) (model.AnchorPosition, error) {
	if anchor == nil || anchor.BlockID == nil || *anchor.BlockID == "" {
		return model.AnchorPosition{}, nil
	}
	path, err := s.deps.Docs.BlockPath(docs.WithoutRecoveryWait(ctx), anchor.ArtifactID, *anchor.BlockID)
	if err == nil {
		return model.AnchorPosition{AnchorBlock: &path}, nil
	}
	code, documentError := documentErrorCode(err)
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
