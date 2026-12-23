// message_corrections.go is PATCH and DELETE /api/v1/messages/{id} and PATCH and DELETE
// /api/v2/messages/{id}: the author of an issue message replaces its body, or withdraws it, each
// version's route running the one work (editMessageAs, deleteMessageAs). They are the message
// twins of editComment (comment_actions.go) and deleteComment (comment_delete.go), with what a
// message does not have left out: it carries no anchor and so no document margin mark, no
// suggestion and no fallback copy, and its pending sends are rows of message_deliveries.
//
// Each runs in the two phases the message create does (createStoredMessage): a read phase that
// takes the issue's owner lock and reads and plans everything the write decides on, holding no
// transaction id, and one batch that sends every write and is committed (store.RunWrite). A
// message does no document work, so neither joins a document ledger.
package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type editMessageInput struct {
	Body  string       `json:"body" required:"true"`
	Actor *model.Actor `json:"actor"`
}

func (s *server) lockedMessageForCorrection(
	w http.ResponseWriter, r *http.Request, tx pgx.Tx, actor model.Actor, verb, past string,
) (model.Message, time.Time, bool) {
	message, err := s.loadMessage(r.Context(), tx, "", r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Message{}, time.Time{}, false
	}
	var now time.Time
	if message.IssueKey != nil {
		if _, err := s.lockIssue(r.Context(), tx, *message.IssueKey); err != nil {
			s.writeHandlerError(w, r, err)
			return model.Message{}, time.Time{}, false
		}
		if message, err = scanMessage(tx.QueryRow(r.Context(), `
			select `+messageColumns+`, now() from messages where id = $1
		`, message.ID), &now); err != nil {
			s.writeHandlerError(w, r, err)
			return model.Message{}, time.Time{}, false
		}
	}
	if !message.Author.SameAs(actor) {
		refuseNotTheAuthor(w, r, "message", verb, message.Author, actor)
		return model.Message{}, time.Time{}, false
	}
	if message.IssueKey == nil {
		writeError(w, r, apicode.NotAnIssueMessage,
			"only a message on an issue is "+past+": this one belongs to a conversation")
		return model.Message{}, time.Time{}, false
	}
	if message.DeletedAt != nil {
		s.writeHandlerError(w, r, deletedPostError(refs.ItemMessage))
		return model.Message{}, time.Time{}, false
	}
	return message, now.UTC(), true
}

func (s *server) editMessage(w http.ResponseWriter, r *http.Request) {
	if !requireUUIDPath(w, r, "message", apicode.MessageIDInput) {
		return
	}
	var input editMessageInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor, ok := s.correctionActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.editMessageAs(w, r, actor, input)
}

func (s *server) editMessageAs(w http.ResponseWriter, r *http.Request, actor model.Actor, input editMessageInput) {
	input.Body = pmdoc.LineFeeds(input.Body)
	if strings.TrimSpace(input.Body) == "" {
		writeError(w, r, apicode.InvalidMessage, "message body is required")
		return
	}
	if err := blockBoundError(itemblocks.Check("body", input.Body)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	message, editedAt, ok := s.lockedMessageForCorrection(w, r, tx, actor, "edit", "edited")
	if !ok {
		return
	}
	previousBody := message.Body
	history, err := postBodyHistoryStep(refs.ItemMessage, message.ID, previousBody, actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	message.Body = input.Body
	message.EditedAt = &editedAt
	referenceChanges, index, err := s.planEditedItem(
		r.Context(), tx, message.Author, refs.ItemMessage, message.ID, previousBody, message.Body, editedAt, nil)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	correction, logins, err := s.messageCorrectionEvent(r.Context(), tx, &message, "message.edited", actor, referenceChanges)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// An edit of a message's words made for a run (store.WithRun, which withinGoingRun puts on a
	var messageNode graphstore.Uncaused
	if previousBody != message.Body {
		if messageNode, err = planMessageChangedForRun(r.Context(), tx, message, editedAt, actor); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if err := s.hydrateWrittenMessage(r.Context(), tx, &message); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var event model.Event
	if err := store.RunWrite(r.Context(), tx, func(b *store.WriteBatch) error {
		if err := history(b); err != nil {
			return err
		}
		b.Queue("", `
			update messages
			set body = $2, edited_at = $3
			where id = $1
		`, message.ID, message.Body, editedAt)
		if err := index(b); err != nil {
			return err
		}
		graphstore.QueueNodes(b, messageNode)
		if err := s.queueLoggedEventOn(b, correction, logins, "message", message.ID, func(appended model.Event) { event = appended }); err != nil {
			return err
		}
		graphstore.QueueCaused(b, messageNode, graphstore.LatestEvent)
		return nil
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), event)
	WriteJSON(w, http.StatusOK, message)
}

func (s *server) deleteMessage(w http.ResponseWriter, r *http.Request) {
	if !requireUUIDPath(w, r, "message", apicode.MessageIDInput) {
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
	s.deleteMessageAs(w, r, actor)
}

func (s *server) deleteMessageAs(w http.ResponseWriter, r *http.Request, actor model.Actor) {
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	message, deletedAt, ok := s.lockedMessageForCorrection(w, r, tx, actor, "delete", "deleted")
	if !ok {
		return
	}
	referenceChanges, clear, err := s.clearDeletedPostBody(
		r.Context(), tx, refs.ItemMessage, message.ID, message.Body, false, message.Author, actor, deletedAt)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// A delete made for a run (store.WithRun, which withinGoingRun puts on a request naming its
	messageNode, err := planMessageChangedForRun(r.Context(), tx, message, deletedAt, actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	message.Body = ""
	message.DeletedAt = &deletedAt
	message.DeletedBy = &actor
	correction, logins, err := s.messageCorrectionEvent(r.Context(), tx, &message, "message.deleted", actor, referenceChanges)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.hydrateWrittenMessage(r.Context(), tx, &message); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var pending []model.MessageDelivery
	var receipts []model.Event
	for index := range message.Deliveries {
		attempt := &message.Deliveries[index]
		if attempt.State != model.DeliveryStatePending {
			continue
		}
		pending = append(pending, *attempt)
		attempt.State, attempt.Error = deliveryOutcome(deletedPostDeliveryError, false)
		attempt.HeldReason, attempt.HeldAt = nil, nil
		receipts = append(receipts, messageDeliveryReceipt(message, message.Author, *attempt, ""))
	}
	appended := make([]model.Event, 0, len(receipts)+1)
	collect := func(event model.Event) { appended = append(appended, event) }
	if err := store.RunWrite(r.Context(), tx, func(b *store.WriteBatch) error {
		if err := clear(b); err != nil {
			return err
		}
		queueDeletedPostSettlement(b, message.ID, messageAttemptsRead(pending))
		graphstore.QueueNodes(b, messageNode)
		for _, receipt := range receipts {
			if err := s.deps.Events.QueueAppend(b, receipt, collect); err != nil {
				return err
			}
		}
		if err := s.queueLoggedEventOn(b, correction, logins, "message", message.ID, collect); err != nil {
			return err
		}
		graphstore.QueueCaused(b, messageNode, graphstore.LatestEvent)
		return nil
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), appended...)
	WriteJSON(w, http.StatusOK, message)
}

func (s *server) messageCorrectionEvent(
	ctx context.Context,
	tx pgx.Tx,
	message *model.Message,
	eventType string,
	actor model.Actor,
	changes model.ReferenceChanges,
) (model.Event, *events.Logins, error) {
	if err := hydrateMessageReplyBlocks(ctx, tx, everyReader, message); err != nil {
		return model.Event{}, nil, err
	}
	thread, err := loadMessageReplyThread(ctx, tx, *message)
	if err != nil {
		return model.Event{}, nil, err
	}
	root, err := messageThreadRoot(ctx, tx, message.ID, message.InReplyTo)
	if err != nil {
		return model.Event{}, nil, err
	}
	payload := thread.payload(*message, changes)
	if message.DeletedAt != nil {
		payload.ReplyBody = ""
		payload.ReplyBlock = deleteEventReplyBlock(payload.ReplyBlock)
	}
	return messageEvent(*message, eventType, actor, payload), events.ThreadLoginsOf(root), nil
}

// (deleteMessage), each made for a run (store.WithRun, which withinGoingRun puts on a request
func planMessageChangedForRun(ctx context.Context, tx pgx.Tx, message model.Message, at time.Time, by model.Actor) (graphstore.Uncaused, error) {
	return graphstore.PlanChangedForRun(ctx, at, by, func() (graphstore.Node, error) {
		project, _, err := graphstore.ScopeOf(ctx, tx, message.IssueKey, nil)
		if err != nil {
			return graphstore.Node{}, err
		}
		return graphstore.MessageNode(message.ID, project, nil, message.Author, message.CreatedAt), nil
	})
}
