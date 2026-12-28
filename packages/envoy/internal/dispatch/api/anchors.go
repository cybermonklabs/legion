package api

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const blockRangeAnchorDescription = "A comment may set anchor.block_range to a block ID, an exact range within that block, and the quote at that range. If the live document no longer holds that quote at that range in that block, the server refuses the comment with 409 ANCHOR_ORPHANED. "

var anchorBlockChangedRefusal = apicode.Refusal{Condition: apicode.AnchorBlockChanged, Code: apicode.AnchorOrphaned}

func (s *server) resolveAnchor(ctx context.Context, tx pgx.Tx, owner owner, input *model.AnchorInput, kind docs.MarkKind, rowID string, actor model.Actor) (*model.Anchor, string, *docs.VersionResult, error) {
	if input == nil {
		return nil, "", nil, nil
	}
	if input.SourceRange != nil || input.SourceSnapshot != nil {
		return nil, "", nil, s.verifyQuoteSource(ctx, tx, owner, input, kind)
	}
	artifactRef := strings.TrimSpace(input.Artifact)
	if artifactRef == "" {
		return nil, "", nil, errorf(apicode.InvalidAnchor, "anchor artifact is required")
	}
	block := input.BlockRange
	quotePath := input.Quote != nil && input.MarkID == nil && block == nil
	markPath := input.Quote == nil && input.MarkID != nil && input.Occurrence == nil && block == nil
	blockPath := block != nil && input.Quote == nil && input.MarkID == nil && input.Occurrence == nil && kind == docs.MarkComment
	if !quotePath && !markPath && !blockPath {
		return nil, "", nil, errorf(apicode.InvalidAnchor, "anchor must provide quote with optional occurrence, mark_id, or block_range for a comment")
	}
	if input.Quote != nil && *input.Quote == "" {
		return nil, "", nil, errorf(apicode.InvalidAnchor, "anchor quote must not be empty")
	}
	if input.MarkID != nil && strings.TrimSpace(*input.MarkID) == "" {
		return nil, "", nil, errorf(apicode.InvalidAnchor, "anchor mark_id must not be empty")
	}
	if blockPath && (strings.TrimSpace(block.BlockID) == "" || block.Quote == "" || block.From < 0 || block.To <= block.From) {
		return nil, "", nil, errorf(apicode.InvalidAnchor, "anchor block_range requires a block_id, a nonempty quote and a valid range")
	}
	artifact, err := s.loadAnchorArtifact(ctx, tx, owner, artifactRef)
	if err != nil {
		return nil, "", nil, err
	}
	if artifact.Kind != "doc" {
		return nil, "", nil, errorf(apicode.NotDocument, "anchors require a document artifact")
	}
	mutation := goingMutation(ctx)
	if mutation != nil && kind == docs.MarkSuggestion {
		if input.Quote == nil {
			return nil, "", nil, errGoingMutation
		}
		ctx, err = mutation.guardDocument(ctx, artifact)
		if err != nil {
			return nil, "", nil, err
		}
	}

	anchor := model.Anchor{ArtifactID: artifact.ID}
	var anchored docs.Anchored
	if quotePath || blockPath {
		anchor.MarkID = rowID
		var quote string
		if quotePath {
			quote = *input.Quote
		}
		anchored, err = s.deps.Docs.MarkQuote(ctx, artifact.ID, docs.MarkSpec{
			Kind:       kind,
			ID:         rowID,
			By:         actor,
			BlockRange: block,
		}, quote, input.Occurrence)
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

func (s *server) verifyQuoteSource(ctx context.Context, tx pgx.Tx, owner owner, input *model.AnchorInput, kind docs.MarkKind) error {
	if input.Quote != nil || input.MarkID != nil || input.Occurrence != nil || input.BlockRange != nil ||
		(input.SourceRange != nil && input.SourceSnapshot != nil) || kind != docs.MarkComment || owner.ArtifactID == nil {
		return errorf(apicode.InvalidAnchor, "use one source_range or source_snapshot for a project document comment without a mark")
	}
	var start, end pmdoc.QuoteSourcePoint
	var snapshot []byte
	if selected := input.SourceRange; selected != nil {
		if !validSourcePoint(selected.Start) || !validSourcePoint(selected.End) ||
			len(selected.SHA256) != 64 || strings.ToLower(selected.SHA256) != selected.SHA256 {
			return errorf(apicode.InvalidAnchor, "anchor source_range requires two block IDs with offsets and a lowercase SHA-256 digest")
		}
		if _, err := hex.DecodeString(selected.SHA256); err != nil {
			return errorf(apicode.InvalidAnchor, "anchor source_range requires a lowercase SHA-256 digest")
		}
		start = pmdoc.QuoteSourcePoint{BlockID: selected.Start.BlockID, Offset: *selected.Start.Offset}
		end = pmdoc.QuoteSourcePoint{BlockID: selected.End.BlockID, Offset: *selected.End.Offset}
	} else {
		data, err := base64.StdEncoding.DecodeString(*input.SourceSnapshot)
		if err != nil || len(data) == 0 {
			return errorf(apicode.InvalidAnchor, "anchor source_snapshot requires a base64-encoded snapshot")
		}
		snapshot = data
	}
	artifactRef := strings.TrimSpace(input.Artifact)
	if artifactRef == "" {
		return errorf(apicode.InvalidAnchor, "anchor artifact is required")
	}
	artifact, err := s.loadAnchorArtifact(ctx, tx, owner, artifactRef)
	if err != nil {
		return err
	}
	if artifact.Kind != "doc" {
		return errorf(apicode.NotDocument, "anchors require a document artifact")
	}
	if artifact.SessionID != nil {
		return errorf(apicode.InvalidAnchor, "quote source requires a project document")
	}
	if selected := input.SourceRange; selected != nil {
		return s.deps.Docs.VerifyQuoteSourceRange(ctx, artifact.ID, start, end, selected.SHA256, selected.TableCells)
	}
	return s.deps.Docs.VerifyQuoteSnapshot(ctx, artifact.ID, snapshot)
}

func validSourcePoint(point model.AnchorSourcePoint) bool {
	return strings.TrimSpace(point.BlockID) != "" && point.Offset != nil && *point.Offset >= 0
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
