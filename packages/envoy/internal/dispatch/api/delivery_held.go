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
	Reason *string      `json:"reason,omitempty" enum:"record_unsaved,behind_undecided,undecided_input,awaiting_take"`
}

type sessionHeldInput struct {
	Actor  *model.Actor `json:"actor"`
	Count  *int         `json:"count"`
	Reason *string      `json:"reason,omitempty" enum:"record_unsaved,behind_undecided,undecided_input,output_unsaved,output_and_messages"`
}

type sessionHeldResponse struct {
	SessionID  string  `json:"session_id"`
	HeldCount  int     `json:"held_count"`
	HeldReason *string `json:"held_reason" enum:"record_unsaved,behind_undecided,undecided_input,output_unsaved,output_and_messages"`
}

// validHeldReason is message_delivery_held_reason_valid: an attempt's reasons. awaiting_take is an
// attempt that waits behind no undecided input and no unsaved record, only for its own take or the
// save of its row, such as one queued behind its session's running turn.
func validHeldReason(reason *string) bool {
	return reason != nil && (*reason == "record_unsaved" || *reason == "behind_undecided" ||
		*reason == "undecided_input" || *reason == "awaiting_take")
}

// validSessionHeldReason is session_holds_held_reason_check: the reasons of the session's held
// identities, which awaiting_take is not, and of the session's own output, which no attempt takes.
func validSessionHeldReason(reason *string) bool {
	return reason != nil && (*reason == "record_unsaved" || *reason == "behind_undecided" ||
		*reason == "undecided_input" || *reason == "output_unsaved" || *reason == "output_and_messages")
}

func refuseUnprovenHeldReport(ctx context.Context, q queryer, actor model.Actor, issue *string) error {
	if actor.Proven {
		return nil
	}
	var requiresProof bool
	err := q.QueryRow(ctx, `select exists (
		select 1 from (
			select project_key from issues where key = $2::text
			union all
			select project_key from session_projects where session_id = $1
			union all
			select i.project_key from issue_role_session_holders h
			join issues i on i.key = h.issue_key where h.session = $1
			union all
			select jsonb_array_elements_text(r.projects -> $1::text)
			from route_roster_session_projects r
		) own join projects p on p.key = own.project_key
		where p.proven_sessions
	)`, actor.ID, issue).Scan(&requiresProof)
	if err != nil {
		return err
	}
	if requiresProof {
		return errorf(apicode.HeldNotProven, "held reports for this session require a credential that proves the session because a project records proven sessions")
	}
	return nil
}

func (s *server) recordDeliveryHeld(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !requireBearerCaller(w, r, apicode.HeldForbidden, "held reports require an agent bearer token") {
		return
	}
	input := v2Body[deliveryHeldInput](r)
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	if input.Held == nil || (*input.Held && !validHeldReason(input.Reason)) ||
		(input.Reason != nil && *input.Reason != "" && !validHeldReason(input.Reason)) {
		writeError(w, r, apicode.HeldInput, "held is required; a held attempt needs record_unsaved, behind_undecided, undecided_input or awaiting_take as its reason")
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
	// Until the relay settles the attempt it names no session, and the session its committed
	// intent names may report on it as that session may accept it (acceptDeliveryAs).
	intentNamesActor := false
	if actor.Kind == "session" && attempt.SessionID == "" && attempt.State == model.DeliveryStatePending {
		intentNamesActor, err = messageIntentNamesSession(ctx, tx, message, number, actor.ID)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if actor.Kind != "session" || (actor.ID != attempt.SessionID && !intentNamesActor) {
		writeError(w, r, apicode.HeldForbidden, "only the attempt's session may report its held state")
		return
	}
	if err := refuseUnprovenHeldReport(ctx, tx, actor, message.IssueKey); err != nil {
		s.writeHandlerError(w, r, err)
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
		set held_reason = $3, held_at = case when $3::text is null then null else coalesce(held_at, now()) end,
			session_id = $4
		where message_id = $1 and attempt = $2 returning `+messageDeliveryColumns, message.ID, number, reason, actor.ID))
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
	if !s.requireAuthenticated(w, r) || !requireBearerCaller(w, r, apicode.HeldForbidden, "held reports require an agent bearer token") {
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
	if input.Count == nil || *input.Count < 0 || !fitsIntegerColumn(*input.Count) || (*input.Count > 0 && !validSessionHeldReason(input.Reason)) {
		writeError(w, r, apicode.HeldInput, "count must be a nonnegative integer; a positive count needs record_unsaved, behind_undecided, undecided_input, output_unsaved or output_and_messages as its reason")
		return
	}
	if err := refuseUnprovenHeldReport(r.Context(), s.deps.Store.Pool, actor, nil); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	response := sessionHeldResponse{SessionID: id, HeldCount: *input.Count}
	if *input.Count > 0 {
		response.HeldReason = input.Reason
	}
	ctx := r.Context()
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	// The row as it stands, locked where it exists, so a report that changes nothing appends no
	// event; a session with no row holds nothing.
	before := sessionHeldResponse{SessionID: id}
	err = tx.QueryRow(ctx, `select held_count, held_reason from session_holds where session_id = $1 for update`, id).
		Scan(&before.HeldCount, &before.HeldReason)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		s.writeHandlerError(w, r, err)
		return
	}
	if before.HeldCount == response.HeldCount && deref(before.HeldReason) == deref(response.HeldReason) {
		WriteJSON(w, http.StatusOK, response)
		return
	}
	if *input.Count == 0 {
		_, err = tx.Exec(ctx, `delete from session_holds where session_id = $1`, id)
	} else {
		_, err = tx.Exec(ctx, `insert into session_holds (session_id, held_count, held_reason)
			values ($1, $2, $3) on conflict (session_id) do update
			set held_count = excluded.held_count, held_reason = excluded.held_reason`, id, *input.Count, input.Reason)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	event, err := s.appendEvent(ctx, tx, model.Event{Type: "session_held.updated", Actor: actor, Payload: model.SessionHeldEventPayload{
		SessionID: id, HeldCount: response.HeldCount, HeldReason: response.HeldReason,
	}})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, event)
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
