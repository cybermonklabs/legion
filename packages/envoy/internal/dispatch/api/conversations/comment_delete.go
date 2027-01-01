package conversations

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) deleteComment(w http.ResponseWriter, r *http.Request) {
	if s.RefusedDirectPostWrite(w, r) {
		return
	}
	if !core.RequireUUIDPath(w, r, "comment", apicode.CommentIDInput) {
		return
	}
	var input core.ActorInput
	if !s.DecodeOptionalJSON(w, r, &input) {
		return
	}
	actor, ok := conversationkit.Of(s.Server).CorrectionActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.deleteCommentAs(w, r, actor)
}

const commentDeleteDeadlockAttempts = 5

// deleteCommentAs deletes the comment again after a deadlock. While the fill of the row keys runs, the write of an attempt
// can wait for the row of its post, comment or message, which the delete holds as it comes to the attempts.
func (s *Server) deleteCommentAs(w http.ResponseWriter, r *http.Request, actor model.Actor) {
	if !s.requireCommentReads(w, r) {
		return
	}
	for attempt := 1; ; attempt++ {
		answer, err := s.deleteCommentAttempt(r, actor)
		if err == nil {
			conversationkit.AnswerPost(w, r, http.StatusOK, answer)
			return
		}
		if attempt == commentDeleteDeadlockAttempts || !store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
}

func (s *Server) deleteCommentAttempt(r *http.Request, actor model.Actor) (model.Comment, error) {
	tx, comment, err := s.beginCommentCorrection(r.Context(), r.PathValue("id"), actor, "delete")
	if err != nil {
		return model.Comment{}, err
	}
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.Deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	documentCtx = docs.WithCommentMarks(documentCtx)
	artifactName, err := conversationkit.Of(s.Server).CommentArtifactName(r.Context(), tx, comment)
	if err != nil {
		return model.Comment{}, err
	}
	quoteIsBody := false
	rejectedInsert := false
	if comment.Suggestion != nil && comment.Anchor != nil && (comment.Suggestion.Accepted == nil || !*comment.Suggestion.Accepted) {
		storedKind, err := loadStoredSuggestion(r.Context(), tx, comment.ID)
		if err != nil {
			return model.Comment{}, err
		}
		var kind string
		markGone := comment.Suggestion.Accepted != nil
		retired := false
		if !markGone {
			kind, err = s.Deps.Docs.RejectDeletedCommentSuggestion(documentCtx, comment.Anchor.ArtifactID, comment.ID, comment.Anchor.MarkID, actor)
			if errors.Is(err, docs.ErrRetiredDocumentKeepsText) {
				retired = true
			} else if err != nil {
				if !errors.Is(err, docs.ErrAnchorOrphaned) {
					return model.Comment{}, err
				}
				if err := recordOrphanedCommentAnchor(ledger, &comment); err != nil {
					return model.Comment{}, err
				}
				markGone = true
			}
		}
		rejectedInsert = kind == "insert"
		if rejectedInsert {
			artifact, err := documentkit.LoadLiveArtifactRowByID(r.Context(), tx, comment.Anchor.ArtifactID)
			if err == nil {
				err = documentkit.Of(s.Server).RequirePlanDocumentWrite(r, tx, artifact, actor)
			}
			if err != nil {
				return model.Comment{}, err
			}
		}
		quoteIsBody = rejectedInsert || storedKind == "insert" ||
			((markGone || retired) && storedKind == "" && comment.Anchor.Quote == comment.Suggestion.ReplaceWith)
	}
	var renamedVersion *model.RenamedVersion
	if comment.Suggestion != nil && comment.Suggestion.Accepted != nil && *comment.Suggestion.Accepted && comment.Anchor != nil {
		renamed, err := renameAcceptedVersion(r.Context(), tx, ledger, comment)
		if err != nil {
			return model.Comment{}, err
		}
		renamedVersion = renamed
	}
	deletedAt, err := ledger.Now(r.Context())
	if err != nil {
		return model.Comment{}, err
	}
	deletedAt = deletedAt.UTC()
	referenceChanges, clear, err := s.clearDeletedPostBody(
		ledger.ReadContext(r.Context()), tx, refs.ItemComment, comment.ID, comment.Body, quoteIsBody, comment.Author, actor, deletedAt)
	if err != nil {
		return model.Comment{}, err
	}
	if err := ledger.Queue(clear); err != nil {
		return model.Comment{}, err
	}
	comment.Body = ""
	comment.Suggestion = nil
	if quoteIsBody {
		comment.Anchor.Quote, comment.Anchor.TornParts = "", ""
	}
	comment.DeletedAt = &deletedAt
	comment.DeletedBy = &actor
	if err := s.projectThreadMark(documentCtx, tx, ledger, comment, actor); err != nil {
		return model.Comment{}, err
	}
	var settled *docs.VersionResult
	if rejectedInsert {
		written, err := s.Deps.Docs.SettleVersion(documentCtx, comment.Anchor.ArtifactID, actor)
		if err != nil {
			return model.Comment{}, err
		}
		if written.Wrote {
			settled = &written
		}
	}
	commentNode, err := planCommentChangedForRun(r.Context(), tx, comment, deletedAt, actor)
	if err != nil {
		return model.Comment{}, err
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, commentNode)
		return nil
	}); err != nil {
		return model.Comment{}, err
	}
	answer, err := s.hydrateWrittenComment(r.Context(), tx, ledger, actor, comment)
	if err != nil {
		return model.Comment{}, err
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
		return model.Comment{}, err
	}
	events := make([]*model.Event, 0, len(receipts)+1)
	for _, receipt := range receipts {
		appended, err := s.QueueEvent(ledger, receipt)
		if err != nil {
			return model.Comment{}, err
		}
		events = append(events, appended)
	}
	payload, logins, err := s.commentCorrectionPayload(r.Context(), tx, ledger, &comment, artifactName, referenceChanges)
	if err != nil {
		return model.Comment{}, err
	}
	payload.RenamedVersion = renamedVersion
	event, err := s.QueueLoggedEvent(ledger, model.CommentDeleted.New(
		core.OwnerOf(comment.IssueKey, comment.ArtifactID).Event(actor), actor, payload,
	), logins, "comment", comment.ID)
	if err != nil {
		return model.Comment{}, err
	}
	events = append(events, event)
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, commentNode, graphstore.LatestEvent)
		return nil
	}); err != nil {
		return model.Comment{}, err
	}
	removed, err := s.RemoveDeletedThreadCheckIn(r.Context(), tx, ledger, comment, actor)
	if err != nil {
		return model.Comment{}, err
	}
	if removed != nil {
		events = append(events, removed)
	}
	if settled != nil {
		versionEvent, err := documentkit.Of(s.Server).CommitArtifactVersionEvent(ledger, core.OwnerOf(comment.IssueKey, comment.ArtifactID), actor, comment.Anchor.ArtifactID, artifactName, *settled, nil)
		if err != nil {
			return model.Comment{}, err
		}
		events = append(events, versionEvent)
	}
	s.PublishFirst(r.Context(), ledger, events...)
	if err := ledger.Commit(r.Context()); err != nil {
		return model.Comment{}, err
	}
	return answer, nil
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
	return &renamed, core.QueueExec(ledger, `
		update artifact_versions set summary = $3, renamed_by_delete = $4 where artifact_id = $1 and number = $2
	`, artifactID, renamed.Number, renamed.Summary, comment.ID)
}
