package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type toolApprovalInput struct {
	RequestID string `json:"request_id" required:"true"`
	TurnID    string `json:"turn_id" required:"true"`
	Decision  string `json:"decision" required:"true"`
	Reason    string `json:"reason,omitempty"`
}

func (*toolApprovalInput) validateJSONBody(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return invalidJSONBody(err)
	}
	for key := range fields {
		switch key {
		case "request_id", "turn_id", "decision", "reason":
		default:
			return errorf(apicode.InvalidDecision, "Send only request_id, turn_id, decision and an optional denial reason.")
		}
	}
	return nil
}

type toolApprovalReceipt struct {
	Outcome string `json:"outcome" required:"true"`
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/agents/{session_id}/tool-approvals", Auth: authAny,
		Sight: sightUntilPrivate,
		Description: "Submit approve or deny for one native request in this session and turn. Only a bridge denial accepts a reason. " +
			"Dispatch identifies the person under the same rules as Send. The response is submitted, refused or unavailable. " +
			"A submission is not a verdict: the live view reports the native outcome. A timeout does not recall a submitted decision.",
		Handler:  s.submitToolApproval,
		Resource: "tool-approvals", Kind: kindCollection,
		Body:        requestBody{Kind: bodyJSON, Type: toolApprovalInput{}},
		Shape:       routeShape{Status: http.StatusOK, Response: toolApprovalReceipt{}},
		OAuthScopes: v2PersonScope,
		Scope:       scopeSession, SessionPath: "session_id",
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal,
			{Condition: apicode.ToolApprovalSession, Code: apicode.SessionIDInput},
			{Condition: apicode.ToolApprovalInvalid, Code: apicode.InvalidDecision},
			{Condition: apicode.ToolApprovalUnanswered, Code: apicode.AgentNoAnswer},
			{Condition: apicode.InterruptUnavailable, Code: apicode.StreamUnavailable},
		},
	}
})

func (s *server) submitToolApproval(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	sessionID := r.PathValue("session_id")
	if len(sessionID) != 36 || uuid.Validate(sessionID) != nil {
		writeError(w, r, apicode.SessionIDInput, "session_id must be a session uuid")
		return
	}
	input := v2Body[toolApprovalInput](r)
	if !agentstream.ValidTurnID(input.TurnID) || !agentstream.ValidTurnID(input.RequestID) ||
		(input.Decision != "approve" && input.Decision != "deny") || (input.Decision == "approve" && input.Reason != "") {
		writeError(w, r, apicode.InvalidDecision, "Give the current request_id and turn_id and choose approve or deny. Only a denial can include a reason.")
		return
	}
	if s.deps.AgentStream == nil {
		writeError(w, r, apicode.StreamUnavailable, "no agent stream relay is configured")
		return
	}
	ctx, cancel := s.clock().WithTimeout(outlivingTheClient(r), stopAnswerWait)
	defer cancel()
	frame, err := s.deps.AgentStream.Decide(ctx, sessionID, agentstream.ApprovalDecision{
		RequestID: input.RequestID,
		TurnID:    input.TurnID,
		Decision:  input.Decision,
		Reason:    input.Reason,
		Actor:     agentstream.ApprovalActor{Kind: "person", Name: actor.ID},
	})
	if err != nil && !errors.Is(err, agentstream.ErrNoResponder) && !errors.Is(err, context.DeadlineExceeded) {
		writeError(w, r, apicode.StreamUnavailable, "the agent stream could not submit the decision")
		return
	}
	var reply struct {
		Version int    `json:"v"`
		Outcome string `json:"outcome"`
	}
	if err != nil || json.Unmarshal(frame, &reply) != nil || reply.Version != contracts.AgentStreamProtocol ||
		(reply.Outcome != "submitted" && reply.Outcome != "refused" && reply.Outcome != "unavailable") {
		writeError(w, r, apicode.AgentNoAnswer, "The session did not confirm receipt. Check the tool call for its outcome.")
		return
	}
	partialWriteRecipients(r.Context())
	WriteJSON(w, http.StatusOK, toolApprovalReceipt{Outcome: reply.Outcome})
}
