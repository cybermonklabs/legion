package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type deliveryHeldInput struct {
	Actor  *model.Actor `json:"actor"`
	Held   *bool        `json:"held"`
	Reason *string      `json:"reason,omitempty" enum:"record_unsaved,behind_undecided"`
}

type sessionHeldInput struct {
	Actor  *model.Actor `json:"actor"`
	Count  *int         `json:"count"`
	Reason *string      `json:"reason,omitempty" enum:"record_unsaved,behind_undecided"`
}

type sessionHeldResponse struct {
	SessionID  string  `json:"session_id"`
	HeldCount  int     `json:"held_count"`
	HeldReason *string `json:"held_reason" enum:"record_unsaved,behind_undecided"`
}

func validHeldReason(reason *string) bool {
	return reason != nil && (*reason == "record_unsaved" || *reason == "behind_undecided")
}

func (s *server) recordDeliveryHeld(w http.ResponseWriter, r *http.Request) {
	if !requireBearerCaller(w, r, apicode.HeldForbidden, "held reports require an agent bearer token") {
		return
	}
	input := v2Body[deliveryHeldInput](r)
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	if input.Held == nil || (*input.Held && !validHeldReason(input.Reason)) {
		writeError(w, r, apicode.HeldInput, "held is required; a held attempt needs record_unsaved or behind_undecided as its reason")
		return
	}
	number, err := strconv.Atoi(r.PathValue("attempt"))
	if err != nil || number < 1 || !fitsIntegerColumn(number) {
		writeError(w, r, apicode.MessageNotFound, "message delivery not found")
		return
	}
	ctx := r.Context()
	message, err := s.loadMessage(ctx, s.deps.Store.Pool, "", r.PathValue("id"))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.MessageNotFound, "message not found")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	attempt, err := scanMessageDelivery(tx.QueryRow(ctx, `select `+messageDeliveryColumns+`
		from message_deliveries where message_id = $1 and attempt = $2 for update`, message.ID, number))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.MessageNotFound, "message delivery not found")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if actor.Kind != "session" || actor.ID != attempt.SessionID {
		writeError(w, r, apicode.HeldForbidden, "only the attempt's session may report its held state")
		return
	}
	var reason *string
	if *input.Held {
		reason = input.Reason
	}
	if deref(reason) == deref(attempt.HeldReason) {
		WriteJSON(w, http.StatusOK, acceptedDelivery{MessageDelivery: attempt, Body: message.Body, Answered: messageDeliverySettled(attempt)})
		return
	}
	attempt, err = scanMessageDelivery(tx.QueryRow(ctx, `update message_deliveries
		set held_reason = $3, held_at = case when $3::text is null then null else coalesce(held_at, now()) end
		where message_id = $1 and attempt = $2 returning `+messageDeliveryColumns, message.ID, number, reason))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var event model.Event
	if attempt.State != model.DeliveryStatePending {
		event = messageDeliveryReceipt(message, actor, attempt, "")
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			return s.deps.Events.QueueAppend(b, event, func(written model.Event) { event = written })
		}); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if event.ID != 0 {
		s.publish(ctx, event)
	}
	WriteJSON(w, http.StatusOK, acceptedDelivery{MessageDelivery: attempt, Body: message.Body, Answered: messageDeliverySettled(attempt)})
}

func (s *server) recordSessionHeld(w http.ResponseWriter, r *http.Request) {
	if !requireBearerCaller(w, r, apicode.HeldForbidden, "held reports require an agent bearer token") {
		return
	}
	input := v2Body[sessionHeldInput](r)
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	id := r.PathValue("session_id")
	if actor.Kind != "session" || actor.ID != id {
		writeError(w, r, apicode.HeldForbidden, "only a session may report its own held count")
		return
	}
	if input.Count == nil || *input.Count < 0 || !fitsIntegerColumn(*input.Count) || (*input.Count > 0 && !validHeldReason(input.Reason)) {
		writeError(w, r, apicode.HeldInput, "count must be a nonnegative integer; a positive count needs record_unsaved or behind_undecided as its reason")
		return
	}
	response := sessionHeldResponse{SessionID: id, HeldCount: *input.Count}
	var err error
	if *input.Count == 0 {
		_, err = s.deps.Store.Pool.Exec(r.Context(), `delete from session_holds where session_id = $1`, id)
	} else {
		response.HeldReason = input.Reason
		_, err = s.deps.Store.Pool.Exec(r.Context(), `insert into session_holds (session_id, held_count, held_reason)
			values ($1, $2, $3) on conflict (session_id) do update
			set held_count = excluded.held_count, held_reason = excluded.held_reason`, id, *input.Count, input.Reason)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, response)
}

func (s *server) sessionHeldStates(ctx context.Context, ids []string) (map[string]sessionHeldResponse, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `select session_id, held_count, held_reason
		from session_holds where session_id = any($1::text[])`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	states := make(map[string]sessionHeldResponse)
	for rows.Next() {
		var state sessionHeldResponse
		if err := rows.Scan(&state.SessionID, &state.HeldCount, &state.HeldReason); err != nil {
			return nil, err
		}
		states[state.SessionID] = state
	}
	return states, rows.Err()
}
