package conversations

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type EditMessageInput struct {
	Body  string       `json:"body" required:"true"`
	Actor *model.Actor `json:"actor"`
}

func (s *Server) beginMessageCorrection(
	r *http.Request, actor model.Actor, verb, past string,
) (pgx.Tx, model.Message, time.Time, error) {
	var message model.Message
	var now time.Time
	tx, err := s.BeginInTurn(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		if message, err = conversationkit.Of(s.Server).LoadMessage(ctx, tx, "", r.PathValue("id")); err != nil || message.IssueKey == nil {
			return err
		}
		if _, err = s.LockIssue(ctx, tx, *message.IssueKey); err != nil {
			return err
		}
		message, err = conversationkit.ScanMessage(tx.QueryRow(ctx, `
			select `+conversationkit.MessageColumns+`, now() from messages where id = $1
		`, message.ID), &now)
		return err
	})
	if err != nil {
		return nil, model.Message{}, time.Time{}, err
	}
	if err := MessageCorrectionRefusal(message, actor, verb, past); err != nil {
		_ = tx.Rollback(r.Context())
		return nil, model.Message{}, time.Time{}, err
	}
	return tx, message, now.UTC(), nil
}

func (s *Server) requireMessageReads(w http.ResponseWriter, r *http.Request) bool {
	return s.RequireCallerReads(w, r, pgx.ErrNoRows, routing.ProjectPathMessage)
}

func MessageCorrectionRefusal(message model.Message, actor model.Actor, verb, past string) error {
	if err := notTheAuthorRefusal("message", verb, message.Author, actor); err != nil {
		return err
	}
	if message.IssueKey == nil {
		return core.Errorf(apicode.NotAnIssueMessage, "only a message on an issue is %s: this one belongs to a conversation", past)
	}
	return conversationkit.WithdrawnMessageRefusal(message.DeletedAt != nil)
}

func (s *Server) editMessage(w http.ResponseWriter, r *http.Request) {
	if !core.RequireUUIDPath(w, r, "message", apicode.MessageIDInput) {
		return
	}
	var input EditMessageInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actor, ok := conversationkit.Of(s.Server).CorrectionActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.editMessageAs(w, r, actor, input)
}

func (s *Server) editMessageAs(w http.ResponseWriter, r *http.Request, actor model.Actor, input EditMessageInput) {
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.editMessageAs(w, r, actor, input)
	}) {
		return
	}
	body, err := conversationkit.MessageBody(input.Body, apicode.InvalidMessage)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	input.Body = body
	if !s.requireMessageReads(w, r) {
		return
	}
	tx, message, editedAt, err := s.beginMessageCorrection(r, actor, "edit", "edited")
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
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
	correction, logins, err := s.messageCorrectionEvent(r.Context(), tx, &message, model.MessageEdited, actor, referenceChanges)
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
	routing.WriteJSON(w, http.StatusOK, message)
}

func (s *Server) deleteMessage(w http.ResponseWriter, r *http.Request) {
	if !core.RequireUUIDPath(w, r, "message", apicode.MessageIDInput) {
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
	s.deleteMessageAs(w, r, actor)
}

const messageDeleteDeadlockAttempts = 5

func (s *Server) deleteMessageAs(w http.ResponseWriter, r *http.Request, actor model.Actor) {
	if !s.requireMessageReads(w, r) {
		return
	}
	for attempt := 1; ; attempt++ {
		message, appended, err := s.deleteMessageAttempt(r, actor)
		if err == nil {
			s.Publish(r.Context(), appended...)
			routing.WriteJSON(w, http.StatusOK, message)
			return
		}
		if attempt == messageDeleteDeadlockAttempts || !store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
}

func (s *Server) deleteMessageAttempt(r *http.Request, actor model.Actor) (model.Message, []model.Event, error) {
	tx, message, deletedAt, err := s.beginMessageCorrection(r, actor, "delete", "deleted")
	if err != nil {
		return model.Message{}, nil, err
	}
	defer tx.Rollback(r.Context())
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
	correction, logins, err := s.messageCorrectionEvent(r.Context(), tx, &message, model.MessageDeleted, actor, referenceChanges)
	if err != nil {
		return model.Message{}, nil, err
	}
	if message.Deliveries, err = conversationkit.LoadStoredMessageDeliveries(r.Context(), tx, message.ID); err != nil {
		return model.Message{}, nil, err
	}
	laterRelease, err := MessagePostAttempts.laterReleasePending(r.Context(), tx, message.ID)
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
		queueDeletedPostSettlement(b, message.ID, MessagePostAttempts.Read(pending))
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

func (s *Server) messageCorrectionEvent(
	ctx context.Context,
	tx pgx.Tx,
	message *model.Message,
	kind model.EventPayload[model.MessageEventPayload],
	actor model.Actor,
	changes model.ReferenceChanges,
) (model.Event, *events.Logins, error) {
	if err := core.HydrateMessageReplyBlocksForServer(ctx, tx, message); err != nil {
		return model.Event{}, nil, err
	}
	thread, err := loadMessageReplyThread(ctx, tx, *message)
	if err != nil {
		return model.Event{}, nil, err
	}
	root, err := conversationkit.MessageThreadRoot(ctx, tx, message.ID, message.InReplyTo)
	if err != nil {
		return model.Event{}, nil, err
	}
	payload := thread.Payload(*message, changes)
	if message.DeletedAt != nil {
		payload.ReplyBody = ""
		payload.ReplyBlock = conversationkit.DeleteEventReplyBlock(payload.ReplyBlock)
	}
	return conversationkit.MessageEvent(*message, kind, actor, payload), events.ThreadLoginsOf(root), nil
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
