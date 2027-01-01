package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const heldMessagesChange = "held_messages"

var heldReportUnrecordedRefusal = apicode.Refusal{Condition: apicode.HeldReportSessionUnrecorded, Code: apicode.SessionUnrecorded}

type agentChangeInput struct {
	Actor        *model.Actor      `json:"actor"`
	HeldMessages core.HeldMessages `json:"held_messages" required:"true"`
}

var _ routing.JSONBodyValidator = (*agentChangeInput)(nil)

func (input *agentChangeInput) ValidateJSONBody(body []byte) error {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(body, &members); err != nil {
		return core.InvalidJSONBody(err)
	}
	for _, name := range slices.Sorted(maps.Keys(members)) {
		if name != "actor" && name != heldMessagesChange {
			return core.Errorf(apicode.InvalidInput, "The body names %q. It takes one change, held_messages, beside actor.", name)
		}
	}
	var held map[string]json.RawMessage
	if raw, named := members[heldMessagesChange]; named {
		if err := json.Unmarshal(raw, &held); err != nil {
			return core.InvalidJSONBody(err)
		}
	}
	if held == nil {
		return core.Errorf(apicode.InvalidInput, "The body names no change. Give held_messages: {count, reason}.")
	}
	for _, name := range slices.Sorted(maps.Keys(held)) {
		if name != "count" && name != "reason" {
			return core.Errorf(apicode.InvalidInput, "held_messages names %q. It takes count and reason.", name)
		}
	}
	var count *int
	var reason string
	rawReason, reasoned := held["reason"]
	if reasoned {
		if err := json.Unmarshal(rawReason, &reason); err != nil {
			return core.InvalidJSONBody(err)
		}
	}
	switch countErr := json.Unmarshal(held["count"], &count); {
	case countErr != nil || count == nil || *count < 0 || !core.FitsIntegerColumn(*count):
		return core.Errorf(apicode.InvalidInput, "held_messages.count is the number of messages the session holds: an integer from 0 to %d.", core.MaxIntegerColumn)
	case *count == 0 && reasoned:
		return core.Errorf(apicode.InvalidInput, "A count of 0 holds nothing and takes no reason: leave held_messages.reason out.")
	case *count > 0 && !slices.Contains(model.HeldMessageReasons, reason):
		return core.Errorf(apicode.InvalidInput, "A count above 0 takes a reason in held_messages.reason, one of %v.", model.HeldMessageReasons)
	}
	input.HeldMessages = core.HeldMessages{Count: *count, Reason: reason}
	return nil
}

// agentSettingResponse answers each change of PATCH /agents/{session_id}: held_messages as it is now stored, or
// the setting and value that a person asked for, with the agent's reason where it refused the change.
type agentSettingResponse struct {
	Outcome      string             `json:"outcome" enum:"set,refused"`
	HeldMessages *core.HeldMessages `json:"held_messages,omitempty"`
	Setting      string             `json:"setting,omitempty" enum:"model,thinking"`
	Value        string             `json:"value,omitempty"`
	Reason       string             `json:"reason,omitempty"`
}

func (s *Server) changeAgent(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[agentChangeInput](r)
	s.changeHeldMessages(w, r, input.Actor, input.HeldMessages)
}

func (s *Server) changeHeldMessages(w http.ResponseWriter, r *http.Request, actor *model.Actor, held core.HeldMessages) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	session, err := s.BearerSessionActor(r, caller, actor)
	if err == nil {
		err = s.writeHeldMessages(r.Context(), session, held)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, agentSettingResponse{Outcome: "set", HeldMessages: &held})
}

const lockSessionHeld = `
	select coalesce(s.held_count, 0), coalesce(s.held_reason, ''), not $2::boolean and exists (
		select from public.projects p
		where p.proven_sessions and (p.key = s.project_key or p.key = any(s.target_project_keys)
			or p.key in (select written.project_key from public.session_projects written where written.session_id = s.id)))
	from public.agent_sessions s
	where s.id = $1
	for no key update of s`

func (s *Server) writeHeldMessages(ctx context.Context, session model.Actor, held core.HeldMessages) error {
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var stored core.HeldMessages
	var unproven bool
	err = store.AsOwner(ctx, tx, store.OwnerReadsAccess, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, lockSessionHeld, session.ID, session.Proven).Scan(&stored.Count, &stored.Reason, &unproven)
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return core.Errorf(apicode.SessionUnrecorded, "Dispatch holds no record of the session %s yet, so its held messages were not written; send the report again", session.ID)
	case err != nil:
		return fmt.Errorf("lock the row of the session %s: %w", session.ID, err)
	case unproven:
		return core.Errorf(apicode.ActorSessionMismatch, "a project of the session %s records proven sessions, and this credential does not prove the session: report its held messages with the session's own credential", session.ID)
	case stored == held:
		return nil
	}
	if _, err := tx.Exec(ctx, `update public.agent_sessions set held_count = nullif($2::bigint, 0), held_reason = nullif($3::text, '') where id = $1`,
		session.ID, held.Count, held.Reason); err != nil {
		return fmt.Errorf("write the held messages of the session %s: %w", session.ID, err)
	}
	return tx.Commit(ctx)
}
