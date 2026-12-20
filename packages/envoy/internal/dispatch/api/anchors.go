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

// resolveAnchor returns the anchor, its document's name, and the version the anchor snapshot
// wrote (nil when the live document already matched the newest version). The result carries
// what that write moved in the reference graph, which the caller names on its event.
func (s *server) resolveAnchor(ctx context.Context, tx pgx.Tx, owner owner, input *model.AnchorInput, kind docs.MarkKind, rowID string, actor model.Actor) (*model.Anchor, string, *docs.VersionResult, error) {
	if input == nil {
		return nil, "", nil, nil
	}
	artifact, err := s.anchorDocument(ctx, tx, owner, input)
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

// anchorDocument is the document input, an anchor, targets, read on q with what resolveAnchor
// refuses before any document work: an anchor that names no document, both or neither of a quote
// and a mark, or an empty one, a document that is not one of owner's or that a delete marked
// (loadAnchorArtifact), and a file. A capability check of a write that anchors calls it on its
// read-only transaction.
func (s *server) anchorDocument(ctx context.Context, q queryer, owner owner, input *model.AnchorInput) (model.Artifact, error) {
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

// loadAnchorArtifact reads the document an anchor targets, which must be one of owner's, and
// refuses a document an earlier build's delete marked, 410 ARTIFACT_DELETED (artifactDeletedError):
// the anchor writes its mark into the document. The write holds owner's lock, which the removal
// of the document takes too (removeArtifact), and no route of this build writes or clears a delete
// mark, so the delete mark read here is the one the anchor's write would land beside; the read
// takes no row lock, since no write changes the document's key, and the only other update an
// artifact row takes, its event sequence, moves nothing read here.
func (s *server) loadAnchorArtifact(ctx context.Context, q queryer, owner owner, artifactRef string) (model.Artifact, error) {
	return liveArtifact(s.readAnchorArtifact(ctx, q, owner, artifactRef))
}

// readAnchorArtifact is loadAnchorArtifact's read of the document, a deleted one among them. It
// takes any queryer, so the delegation gate can read the document's project before the write
// takes owner's lock: a document's owner never changes. It refuses no deleted document; the
// write does, under that lock (lockOwnerForWrite for a project document, loadAnchorArtifact for
// any document).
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
// during its commit), which says nothing of this one. So ended is true only for a failure met once
// ctx has ended, and only there does a caller fail its read with ctx.Err(): a read that succeeded,
// or had no block to place, answers as it would for a request still present, so the status the
// route writes, which the access log and the request-duration metric count, follows what the read
// met and not when the client left.
func (s *server) anchorBlock(ctx context.Context, anchor *model.Anchor) (position model.AnchorPosition, ended bool) {
	if anchor == nil || anchor.BlockID == nil || *anchor.BlockID == "" {
		return model.AnchorPosition{}, false
	}
	path, err := s.deps.Docs.BlockPath(docs.WithoutRecoveryWait(ctx), anchor.ArtifactID, *anchor.BlockID)
	if err == nil {
		return model.AnchorPosition{AnchorBlock: &path}, false
	}
	code, documentError := documentErrorCode(err)
	switch {
	case ctx.Err() != nil:
		return model.AnchorPosition{}, true
	case documentError && code == apicode.DocServiceUnavailable:
	case errors.Is(err, pmdoc.ErrTargetNotFound):
		return model.AnchorPosition{}, false
	case documentError:
	default:
		code = apicode.InternalError
	}
	// The field names the code by the name both versions give a document code and INTERNAL.
	slog.Warn("dispatch: answer a comment or ask read without its anchor's block position",
		"artifact", anchor.ArtifactID, "block", *anchor.BlockID, "anchor_block_error", code.V1Name(), "error", docs.LoggedError(err))
	return model.AnchorPosition{AnchorBlockError: code.V1Name()}, false
}
