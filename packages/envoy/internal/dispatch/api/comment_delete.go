// comment_delete.go is DELETE /api/v1/comments/{id} and DELETE /api/v2/comments/{id}, one work
// (deleteCommentAs): the author withdraws its own comment. The
// row and its place in the thread stay; the body goes, and with it every copy a read serves as
// the comment's own text that does not follow the cleared column — the block index, each
// block's stored excerpt, the text each revision recorded of a block, the document margin mark,
// the quote of an insert suggestion's anchor that no accept made document text, and the name of
// the document version an accepted suggestion made — each rewritten in the one transaction that
// clears it. The event log's payloads stay as written and are masked at each read
// (attachPostMarks); a reply's events that quote the comment - its creation, and each later event
// of the reply but its own delete, written before this one - keep the preview they froze. The
// delete's own comment.deleted, of a comment that is itself a reply, carries no text of the post
// it answers (commentCorrectionPayload). A pending suggestion's proof is in the document itself,
// so the same transaction rejects it before the clear, except in a retired document, which keeps
// it in its frozen text (docs.ErrRetiredDocumentKeepsText), and where that reject takes an insert's
// words out of the document, writes the document's next version as its settlement would
// (docs.SettleVersion), so every store built from the latest version is written without the words
// before it commits. The document's history keeps them, as it keeps the words of every reject:
// its stored versions and what is read from them, and the quotes other anchors took of them.
package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) deleteComment(w http.ResponseWriter, r *http.Request) {
	if !requireUUIDPath(w, r, "comment", apicode.CommentIDInput) {
		return
	}
	var input actorInput
	if !s.decodeOptionalJSON(w, r, &input) {
		return
	}
	actor, ok := s.correctionActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.deleteCommentAs(w, r, actor)
}

func (s *server) deleteCommentAs(w http.ResponseWriter, r *http.Request, actor model.Actor) {
	s.spellingTries(w, r, nil, func(w http.ResponseWriter, r *http.Request) {
		s.deleteCommentInTry(w, r, actor)
	})
}

// deleteCommentInTry is deleteCommentAs' transaction, which a write whose tree changed under its
// owner lock runs again (spellingTries).
func (s *server) deleteCommentInTry(w http.ResponseWriter, r *http.Request, actor model.Actor) {
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	comment, ok := s.lockedCommentForCorrection(w, r, tx, actor, "delete")
	if !ok {
		return
	}
	documentCtx = docs.WithCommentMarks(documentCtx)
	artifactName, err := s.commentArtifactName(r.Context(), tx, comment)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	quoteIsBody := false
	rejectedInsert := false
	if comment.Suggestion != nil && comment.Anchor != nil && (comment.Suggestion.Accepted == nil || !*comment.Suggestion.Accepted) {
		storedKind, err := loadStoredSuggestion(r.Context(), tx, comment.ID)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		var kind string
		markGone := comment.Suggestion.Accepted != nil
		retired := false
		if !markGone {
			kind, err = s.deps.Docs.RejectDeletedCommentSuggestion(documentCtx, comment.Anchor.ArtifactID, comment.Anchor.MarkID, actor)
			if errors.Is(err, docs.ErrRetiredDocumentKeepsText) {
				retired = true
			} else if err != nil {
				if !errors.Is(err, docs.ErrAnchorOrphaned) {
					s.writeHandlerError(w, r, err)
					return
				}
				if err := recordOrphanedCommentAnchor(ledger, &comment); err != nil {
					s.writeHandlerError(w, r, err)
					return
				}
				markGone = true
			}
		}
		rejectedInsert = kind == "insert"
		quoteIsBody = rejectedInsert || storedKind == "insert" ||
			((markGone || retired) && storedKind == "" && comment.Anchor.Quote == comment.Suggestion.ReplaceWith)
	}
	var renamedVersion *model.RenamedVersion
	if comment.Suggestion != nil && comment.Suggestion.Accepted != nil && *comment.Suggestion.Accepted && comment.Anchor != nil {
		renamed, err := renameAcceptedVersion(r.Context(), tx, ledger, comment)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		renamedVersion = renamed
	}
	deletedAt, err := ledger.Now(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	deletedAt = deletedAt.UTC()
	referenceChanges, clear, err := s.clearDeletedPostBody(
		ledger.ReadContext(r.Context()), tx, refs.ItemComment, comment.ID, comment.Body, quoteIsBody, comment.Author, actor, deletedAt)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := ledger.Queue(clear); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	comment.Body = ""
	comment.Suggestion = nil
	if quoteIsBody {
		comment.Anchor.Quote = ""
	}
	comment.DeletedAt = &deletedAt
	comment.DeletedBy = &actor
	if err := s.projectThreadMark(documentCtx, tx, ledger, comment, actor); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var settled *docs.VersionResult
	if rejectedInsert && !s.deleteLeavesSettlement {
		written, err := s.deps.Docs.SettleVersion(documentCtx, comment.Anchor.ArtifactID, actor)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if written.Wrote {
			settled = &written
		}
	}
	// A delete made for a run (store.WithRun, which withinGoingRun puts on a request naming its
	commentNode, err := planCommentChangedForRun(r.Context(), tx, comment, deletedAt, actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, commentNode)
		return nil
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer, err := s.hydrateWrittenComment(r.Context(), tx, actor, comment)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var pending []model.CommentDelivery
	var receipts []model.Event
	for index := range answer.Deliveries {
		attempt := &answer.Deliveries[index]
		if attempt.State != model.DeliveryStatePending {
			continue
		}
		pending = append(pending, *attempt)
		attempt.State, attempt.Error = deliveryOutcome(deletedPostDeliveryError, false)
		receipts = append(receipts, commentDeliveryReceipt(comment, comment.Author, *attempt))
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		queueDeletedPostSettlement(b, comment.ID, commentAttemptsRead(pending))
		return nil
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	events := make([]*model.Event, 0, len(receipts)+1)
	for _, receipt := range receipts {
		appended, err := s.queueEvent(ledger, receipt)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		events = append(events, appended)
	}
	if err := queueExec(ledger, `
		update comment_fallback_copies set settled_at = now(), published = false
		where comment_id = $1 and settled_at is null
	`, comment.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	payload, logins, err := s.commentCorrectionPayload(r.Context(), tx, &comment, artifactName, referenceChanges)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	payload.RenamedVersion = renamedVersion
	event, err := s.queueLoggedEvent(ledger, ownerOf(comment.IssueKey, comment.ArtifactID).event(
		"comment.deleted",
		actor,
		payload,
	), logins, "comment", comment.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	events = append(events, event)
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, commentNode, graphstore.LatestEvent)
		return nil
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if settled != nil {
		versionEvent, err := s.commitArtifactVersionEvent(ledger, ownerOf(comment.IssueKey, comment.ArtifactID), actor, comment.Anchor.ArtifactID, artifactName, *settled, nil)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		events = append(events, versionEvent)
	}
	if err := ledger.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), appendedEvents(events...)...)
	WriteJSON(w, http.StatusOK, answer)
}

func renameAcceptedVersion(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, comment model.Comment) (*model.RenamedVersion, error) {
	artifactID := comment.Anchor.ArtifactID
	rows, err := tx.Query(ctx, `
		select number from artifact_versions where artifact_id = $1 and accepted_from = $2
	`, artifactID, comment.ID)
	if err != nil {
		return nil, err
	}
	numbers, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return nil, err
	}
	if len(numbers) == 0 {
		ownerColumn, ownerID := commentEventOwner(comment)
		rows, err = tx.Query(ctx, `
			select v.number from artifact_versions v
			where v.artifact_id = $3 and v.named and v.created_at in (
				select e.created_at from events e
				where e.`+ownerColumn+` = $1 and e.type = 'suggestion.accepted' and e.payload ->> 'id' = $2
			)
		`, ownerID, comment.ID, artifactID)
		if err != nil {
			return nil, err
		}
		if numbers, err = pgx.CollectRows(rows, pgx.RowTo[int]); err != nil {
			return nil, err
		}
	}
	if len(numbers) != 1 {
		slog.Warn("dispatch: a deleted comment's accepted suggestion names no single document version, so no version is renamed",
			"comment", comment.ID, "artifact", artifactID, "versions", numbers)
		return nil, nil
	}
	renamed := model.RenamedVersion{
		ArtifactID: artifactID,
		Number:     numbers[0],
		Summary:    acceptedVersionName("", comment.Anchor.Quote, comment.Suggestion.ReplaceWith),
	}
	return &renamed, queueExec(ledger, `
		update artifact_versions set summary = $3, renamed_by_delete = $4 where artifact_id = $1 and number = $2
	`, artifactID, renamed.Number, renamed.Summary, comment.ID)
}
