package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
	r *http.Request, tx pgx.Tx, actor model.Actor, verb, past string,
) (model.Message, time.Time, error) {
	message, err := s.LoadMessage(r.Context(), tx, "", r.PathValue("id"))
	if err != nil {
		return model.Message{}, time.Time{}, err
	}
	var now time.Time
	if message.IssueKey != nil {
		if _, err := s.LockIssue(r.Context(), tx, *message.IssueKey); err != nil {
			return model.Message{}, time.Time{}, err
		}
		if message, err = core.ScanMessage(tx.QueryRow(r.Context(), `
			select `+core.MessageColumns+`, now() from messages where id = $1
		`, message.ID), &now); err != nil {
			return model.Message{}, time.Time{}, err
		}
	}
	if !message.Author.SameAs(actor) {
		return model.Message{}, time.Time{}, core.Errorf(apicode.NotAuthor,
			"only the message author may %s it: Dispatch records %s as its author, and this request writes as %s",
			verb, writerNamed(message.Author), writerNamed(actor))
	}
	if message.IssueKey == nil {
		return model.Message{}, time.Time{}, core.Errorf(apicode.NotAnIssueMessage,
			"only a message on an issue is %s: this one belongs to a conversation", past)
	}
	if message.DeletedAt != nil {
		return model.Message{}, time.Time{}, core.DeletedPostError(refs.ItemMessage)
	}
	return message, now.UTC(), nil
}

func (s *server) requireMessageReads(w http.ResponseWriter, r *http.Request) bool {
	return s.RequireCallerReads(w, r, pgx.ErrNoRows, core.ProjectPathMessageForAPI)
}

func (s *server) editMessage(w http.ResponseWriter, r *http.Request) {
	if !core.RequireUUIDPath(w, r, "message", apicode.MessageIDInput) {
		return
	}
	var input editMessageInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actor, ok := s.CorrectionActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.editMessageAs(w, r, actor, input)
}

func (s *server) editMessageAs(w http.ResponseWriter, r *http.Request, actor model.Actor, input editMessageInput) {
	input.Body = pmdoc.LineFeeds(input.Body)
	if strings.TrimSpace(input.Body) == "" {
		core.WriteError(w, r, apicode.InvalidMessage, "message body is required")
		return
	}
	if err := core.BlockBoundError(itemblocks.Check("body", input.Body)); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !s.requireMessageReads(w, r) {
		return
	}
	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	message, editedAt, err := s.lockedMessageForCorrection(r, tx, actor, "edit", "edited")
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	previousBody := message.Body
	history, err := postBodyHistoryStep(refs.ItemMessage, message.ID, previousBody, actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	message.Body = input.Body
	message.EditedAt = &editedAt
	referenceChanges, index, err := s.planEditedItem(
		r.Context(), tx, message.Author, refs.ItemMessage, message.ID, previousBody, message.Body, editedAt, nil)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	correction, logins, err := s.messageCorrectionEvent(r.Context(), tx, &message, "message.edited", actor, referenceChanges)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var messageNode graphstore.Uncaused
	if previousBody != message.Body {
		if messageNode, err = planMessageChangedForRun(r.Context(), tx, message, editedAt, actor); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if err := s.HydrateWrittenMessage(r.Context(), tx, &message); err != nil {
		s.WriteHandlerError(w, r, err)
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
		if err := s.QueueLoggedEventOn(b, correction, logins, "message", message.ID, func(appended model.Event) { event = appended }); err != nil {
			return err
		}
		graphstore.QueueCaused(b, messageNode, graphstore.LatestEvent)
		return nil
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), event)
	core.WriteJSON(w, http.StatusOK, message)
}

func (s *server) deleteMessage(w http.ResponseWriter, r *http.Request) {
	if !core.RequireUUIDPath(w, r, "message", apicode.MessageIDInput) {
		return
	}
	var input core.ActorInput
	if !s.DecodeOptionalJSON(w, r, &input) {
		return
	}
	actor, ok := s.CorrectionActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.deleteMessageAs(w, r, actor)
}

const messageDeleteDeadlockAttempts = 5

func (s *server) deleteMessageAs(w http.ResponseWriter, r *http.Request, actor model.Actor) {
	if !s.requireMessageReads(w, r) {
		return
	}
	for attempt := 1; ; attempt++ {
		message, appended, err := s.deleteMessageAttempt(r, actor)
		if err == nil {
			s.Publish(r.Context(), appended...)
			core.WriteJSON(w, http.StatusOK, message)
			return
		}
		if attempt == messageDeleteDeadlockAttempts || !store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
}

func (s *server) deleteMessageAttempt(r *http.Request, actor model.Actor) (model.Message, []model.Event, error) {
	tx, err := s.Begin(r.Context())
	if err != nil {
		return model.Message{}, nil, err
	}
	defer tx.Rollback(r.Context())
	message, deletedAt, err := s.lockedMessageForCorrection(r, tx, actor, "delete", "deleted")
	if err != nil {
		return model.Message{}, nil, err
	}
	referenceChanges, clear, err := s.clearDeletedPostBody(
		r.Context(), tx, refs.ItemMessage, message.ID, message.Body, false, message.Author, actor, deletedAt)
	if err != nil {
		return model.Message{}, nil, err
	}
	messageNode, err := planMessageChangedForRun(r.Context(), tx, message, deletedAt, actor)
	if err != nil {
		return model.Message{}, nil, err
	}
	message.Body = ""
	message.DeletedAt = &deletedAt
	message.DeletedBy = &actor
	correction, logins, err := s.messageCorrectionEvent(r.Context(), tx, &message, "message.deleted", actor, referenceChanges)
	if err != nil {
		return model.Message{}, nil, err
	}
	if err := s.HydrateWrittenMessage(r.Context(), tx, &message); err != nil {
		return model.Message{}, nil, err
	}
	laterRelease, err := messagePostAttempts.laterReleasePending(r.Context(), tx, message.ID)
	if err != nil {
		return model.Message{}, nil, err
	}
	var pending []model.MessageDelivery
	var receipts []model.Event
	for index := range message.Deliveries {
		attempt := &message.Deliveries[index]
		if attempt.State != model.DeliveryStatePending || laterRelease(*attempt) {
			continue
		}
		pending = append(pending, *attempt)
		attempt.State, attempt.Error = deliveryOutcome(deletedPostDeliveryError, false)
		receipts = append(receipts, messageDeliveryReceipt(message, message.Author, *attempt, ""))
	}
	appended := make([]model.Event, 0, len(receipts)+1)
	collect := func(event model.Event) { appended = append(appended, event) }
	if err := store.RunWrite(r.Context(), tx, func(b *store.WriteBatch) error {
		if err := clear(b); err != nil {
			return err
		}
		queueDeletedPostSettlement(b, message.ID, messagePostAttempts.read(pending))
		graphstore.QueueNodes(b, messageNode)
		for _, receipt := range receipts {
			if err := s.Deps.Events.QueueAppend(b, receipt, collect); err != nil {
				return err
			}
		}
		if err := s.QueueLoggedEventOn(b, correction, logins, "message", message.ID, collect); err != nil {
			return err
		}
		graphstore.QueueCaused(b, messageNode, graphstore.LatestEvent)
		return nil
	}); err != nil {
		return model.Message{}, nil, err
	}
	if err := tx.Commit(r.Context()); err != nil {
		return model.Message{}, nil, err
	}
	return message, appended, nil
}

func (s *server) messageCorrectionEvent(
	ctx context.Context,
	tx pgx.Tx,
	message *model.Message,
	eventType string,
	actor model.Actor,
	changes model.ReferenceChanges,
) (model.Event, *events.Logins, error) {
	if err := core.HydrateMessageReplyBlocks(ctx, tx, core.EveryReader, message); err != nil {
		return model.Event{}, nil, err
	}
	thread, err := loadMessageReplyThread(ctx, tx, *message)
	if err != nil {
		return model.Event{}, nil, err
	}
	root, err := core.MessageThreadRoot(ctx, tx, message.ID, message.InReplyTo)
	if err != nil {
		return model.Event{}, nil, err
	}
	payload := thread.Payload(*message, changes)
	if message.DeletedAt != nil {
		payload.ReplyBody = ""
		payload.ReplyBlock = deleteEventReplyBlock(payload.ReplyBlock)
	}
	return core.MessageEvent(*message, eventType, actor, payload), events.ThreadLoginsOf(root), nil
}

func planMessageChangedForRun(ctx context.Context, tx pgx.Tx, message model.Message, at time.Time, by model.Actor) (graphstore.Uncaused, error) {
	return graphstore.PlanChangedForRun(ctx, at, by, func() (graphstore.Node, error) {
		project, _, err := graphstore.ScopeOf(ctx, tx, message.IssueKey, nil)
		if err != nil {
			return graphstore.Node{}, err
		}
		return graphstore.MessageNode(message.ID, project, nil, message.Author, message.CreatedAt), nil
	})
}
