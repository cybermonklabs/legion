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

// locateAnchorArtifact validates input's form and loads the document artifact it names on owner,
// through q (the pool for a pre-check read, or tx under the owner's lock).
func (s *server) locateAnchorArtifact(ctx context.Context, q queryer, owner owner, input *model.AnchorInput) (model.Artifact, error) {
	artifactRef := strings.TrimSpace(input.Artifact)
	if artifactRef == "" {
		return model.Artifact{}, errorf(apicode.InvalidAnchor, "anchor artifact is required")
	}
	quotePath := input.Quote != nil && input.MarkID == nil
	markPath := input.Quote == nil && input.MarkID != nil && input.Occurrence == nil
	if !quotePath && !markPath {
		return model.Artifact{}, errorf(apicode.InvalidAnchor, "anchor must provide quote with optional occurrence or mark_id")
	}
	if input.Quote != nil && *input.Quote == "" {
		return model.Artifact{}, errorf(apicode.InvalidAnchor, "anchor quote must not be empty")
	}
	if input.MarkID != nil && strings.TrimSpace(*input.MarkID) == "" {
		return model.Artifact{}, errorf(apicode.InvalidAnchor, "anchor mark_id must not be empty")
	}
	artifact, err := s.loadAnchorArtifact(ctx, q, owner, artifactRef)
	if err != nil {
		return model.Artifact{}, err
	}
	if artifact.Kind != "doc" {
		return model.Artifact{}, errorf(apicode.NotDocument, "anchors require a document artifact")
	}
	return artifact, nil
}

// locateAnchor is the read half split out of resolveAnchor: it finds the anchor's document and
// checks that its quote or mark resolves, refusing with the same codes resolveAnchor answers
// (404 TARGET_NOT_FOUND, 409 TARGET_AMBIGUOUS, 409 ANCHOR_MISSING and the input refusals) while
// placing no mark, taking no lock and writing no version. openAsk runs it before the repeat check
// so an anchor refusal stays ahead of 409 POSSIBLE_REPEAT.
func (s *server) locateAnchor(ctx context.Context, q queryer, owner owner, input *model.AnchorInput, kind docs.MarkKind) error {
	if input == nil {
		return nil
	}
	artifact, err := s.locateAnchorArtifact(ctx, q, owner, input)
	if err != nil {
		return err
	}
	if input.Quote != nil {
		_, err = s.deps.Docs.LocateQuote(ctx, artifact.ID, *input.Quote, input.Occurrence)
		return err
	}
	_, err = s.deps.Docs.VerifyMark(ctx, artifact.ID, kind, *input.MarkID)
	return err
}

// resolveAnchor returns the anchor, its document's name, and the version the anchor snapshot
// wrote (nil when the live document already matched the newest version). The result carries
// what that write moved in the reference graph, which the caller names on its event.
func (s *server) resolveAnchor(ctx context.Context, tx pgx.Tx, owner owner, input *model.AnchorInput, kind docs.MarkKind, rowID string, actor model.Actor) (*model.Anchor, string, *docs.VersionResult, error) {
	if input == nil {
		return nil, "", nil, nil
	}
	artifact, err := s.locateAnchorArtifact(ctx, tx, owner, input)
	if err != nil {
		return nil, "", nil, err
	}

	anchor := model.Anchor{ArtifactID: artifact.ID}
	var anchored docs.Anchored
	// ctx is joined to this handler's transaction (Docs.Join), so both document calls run
	// inside it and read through it.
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
		// The quote branch joined this transaction's write to the document as it wrote its mark
		// (MarkQuote); this one writes nothing into the document, so it joins the write here:
		// after VerifyMark, whose wait must read the room before any fork of it is taken, and
		// before the version below, which is the first call that takes the document's advisory
		// lock. The join is what has every other process store its room of the document first
		// (docs.JoinWrite), and the version must not come before it. For a comment the join made
		// under that lock would be the margin record's own, written into this same transaction
		// later (ProjectMark), and the flush it asked for there would be skipped; an ask writes
		// no margin record, and the join is what keeps the version it pins from being taken over
		// rooms the other processes were never asked to store.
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

// loadAnchorArtifact reads the document an anchor targets, which must be one of owner's. The read
// takes no row lock, since nothing deletes an artifact or changes its key, and the only update an
// artifact row takes, its event sequence, moves nothing read here.
func (s *server) loadAnchorArtifact(ctx context.Context, q queryer, owner owner, artifactRef string) (model.Artifact, error) {
	if owner.IssueKey != nil {
		return docs.ScanArtifact(q.QueryRow(ctx, `
			select `+docs.ArtifactColumns+`
			from artifacts
			where issue_key = $1 and (id::text = $2 or slug = $2)
		`, *owner.IssueKey, artifactRef))
	}
	if owner.ArtifactID == nil {
		return model.Artifact{}, errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
	}
	artifact, err := docs.ScanArtifact(q.QueryRow(ctx, `
		select `+docs.ArtifactColumns+`
		from artifacts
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

// anchorBlock is where anchor's block stands in its document, for the single-record comment and
// ask reads: no position for no anchor, an anchor naming no block, or a block the live document no
// longer holds (a deleted row's cell). The position is one derived field of the read, so a
// document it cannot read leaves the read standing: no position, and an AnchorBlockError naming
// the error as writeHandlerError names a document error (documentErrorCode, in its order), or
// INTERNAL, as it answers an unclassified failure, logged at WARN. Nor does it wait for a failed
// room's recovery (docs.WithoutRecoveryWait), and a failed room is DOC_SERVICE_UNAVAILABLE whatever
// failed it, ahead of a missing block: the room's cause is another operation's, and this read
// never renders, so it says nothing of whether the block can be placed once the room is evicted.
// Only a request that has gone away fails the read, and the request's own context says so: a
// failed room's cause can carry another request's cancellation (a writer whose client went away
// during its commit), which says nothing of this one.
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
	// The field names the code by the name both versions give a document code and INTERNAL.
	slog.Warn("dispatch: answer a comment or ask read without its anchor's block position",
		"artifact", anchor.ArtifactID, "block", *anchor.BlockID, "anchor_block_error", code.V1Name(), "error", err)
	return model.AnchorPosition{AnchorBlockError: code.V1Name()}, nil
}
