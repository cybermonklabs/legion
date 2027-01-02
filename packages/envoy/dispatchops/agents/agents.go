// Package agents declares the operations of one agent's session: the change of what its own program
// reports, the stop of its turn, and the reads of what people wrote to it and of the check-ins that name
// it. Packages
// conversations and checkins of internal/dispatch/api hold the handlers (AgentOperations of each) and the
// statements.
package agents

import (
	"encoding/json"
	"maps"
	"math"
	"net/http"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("agents", routing.Policy{})

var (
	sessionIDMalformed    = apicode.Refusal{Condition: apicode.SessionIDMalformed, Code: apicode.InvalidSessionID}
	actingSessionMismatch = apicode.Refusal{Condition: apicode.ActingSessionMismatch, Code: apicode.ActorSessionMismatch}
)

var Change = routing.Declare(Operations, routing.Operation[ChangeInput, ChangeAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPatch,
		Path:   "/agents/{session_id}",
		Description: "Change one thing of an agent's session: the body names exactly one change, beside actor. The " +
			"change held_messages, {count, reason}, is the report of the session's own program: how many messages the " +
			"session holds because its own message records do not answer, and why. count is 0 or more, and reason, " +
			"record_unsaved, comes with a count above 0 alone. The report states the whole value, so a count of 0 " +
			"clears it, and a report of the stored value writes nothing. GET /api/v1/agents, GET /api/v2/agents and " +
			"both routes of agent states show it as held_messages; nothing that decides a delivery reads it. Only the " +
			"session itself reports its held messages: a credential that proves no session names it in actor (400 " +
			"ACTOR_KIND otherwise), and another session and a person are 403 ACTOR_SESSION_MISMATCH. So is a credential that " +
			"proves no session where a project of the session records proven sessions: the project Dispatch's record of " +
			"the session places it in, one that a credential of the session listed, or one that it wrote in. Each " +
			"refusal writes nothing. A body that names no change or a member the route does not take, a count that is " +
			"missing, below 0 or above 2147483647, a count above 0 without a reason Dispatch knows, a count of 0 " +
			"with a reason, and a session_id that is no session id are 400 INVALID_INPUT. Answers 200 {outcome: set, held_messages}, with the value as it is " +
			"now stored. 503 SESSION_UNRECORDED where Dispatch holds no record of the session, which it makes at the " +
			"session's use and which this change never makes: send it again.",
	},
	Policy: routing.Policy{
		Versions:    routing.OnlyV2,
		Resource:    "agents",
		Kind:        routing.KindItem,
		Key:         "{session_id}",
		Caller:      routing.Caller{Kind: routing.CallerNamedSession, Refusal: apicode.ActorSessionMismatch},
		Sight:       routing.SightOwn,
		Scope:       routing.ScopeSession,
		SessionPath: "session_id",
		Refusals: []apicode.Refusal{
			actingSessionMismatch,
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			{Condition: apicode.HeldReportSessionUnrecorded, Code: apicode.SessionUnrecorded},
		},
	},
})

type ChangeInput struct {
	routing.Chain
	SessionID string `path:"session_id"`
	Body      AgentChangeInput
}

type AgentChangeInput struct {
	Actor        *model.Actor       `json:"actor"`
	HeldMessages model.HeldMessages `json:"held_messages" required:"true"`
}

type ChangeAnswer struct{ Body AgentSettingResponse }

type AgentSettingResponse struct {
	Outcome      string              `json:"outcome" enum:"set"`
	HeldMessages *model.HeldMessages `json:"held_messages,omitempty"`
}

const heldMessagesChange = "held_messages"

var _ routing.JSONBodyValidator = (*AgentChangeInput)(nil)

func (input *AgentChangeInput) ValidateJSONBody(body []byte) error {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(body, &members); err != nil {
		return invalidJSON(err)
	}
	for _, name := range slices.Sorted(maps.Keys(members)) {
		if name != "actor" && name != heldMessagesChange {
			return apicode.Refuse(apicode.InvalidInput, "The body names %q. It takes one change, held_messages, beside actor.", name)
		}
	}
	var held map[string]json.RawMessage
	if raw, named := members[heldMessagesChange]; named {
		if err := json.Unmarshal(raw, &held); err != nil {
			return invalidJSON(err)
		}
	}
	if held == nil {
		return apicode.Refuse(apicode.InvalidInput, "The body names no change. Give held_messages: {count, reason}.")
	}
	for _, name := range slices.Sorted(maps.Keys(held)) {
		if name != "count" && name != "reason" {
			return apicode.Refuse(apicode.InvalidInput, "held_messages names %q. It takes count and reason.", name)
		}
	}
	var count *int
	var reason string
	rawReason, reasoned := held["reason"]
	if reasoned {
		if err := json.Unmarshal(rawReason, &reason); err != nil {
			return invalidJSON(err)
		}
	}
	switch countErr := json.Unmarshal(held["count"], &count); {
	case countErr != nil || count == nil || *count < 0 || *count > math.MaxInt32:
		return apicode.Refuse(apicode.InvalidInput, "held_messages.count is the number of messages the session holds: an integer from 0 to %d.", math.MaxInt32)
	case *count == 0 && reasoned:
		return apicode.Refuse(apicode.InvalidInput, "A count of 0 holds nothing and takes no reason: leave held_messages.reason out.")
	case *count > 0 && !slices.Contains(model.HeldMessageReasons, reason):
		return apicode.Refuse(apicode.InvalidInput, "A count above 0 takes a reason in held_messages.reason, one of %v.", model.HeldMessageReasons)
	}
	input.HeldMessages = model.HeldMessages{Count: *count, Reason: reason}
	return nil
}

// invalidJSON refuses a body whose first value the server read into AgentChangeInput, so err is what
// follows that value and never a member of the wrong type.
func invalidJSON(err error) error {
	return apicode.Refuse(apicode.InvalidJSON, "invalid JSON body: %s", err)
}
