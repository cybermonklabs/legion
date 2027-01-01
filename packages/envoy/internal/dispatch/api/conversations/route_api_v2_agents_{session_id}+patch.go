package conversations

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPatch, Pattern: "/agents/{session_id}", Caller: core.CallerRule{Kind: core.CallerPersonForAPI},
		Versions: core.OnlyV2ForAPI, Sight: core.SightOpenOnlyForAPI,
		Description: "Change an agent: its model, its thinking level, or its conversation, which it takes back from a " +
			"message, under the same caller rules as sending the session a message. The body holds exactly one of model, " +
			"thinking and take_back_turn; anything else is 400 INVALID_BODY, and nothing changes. Dispatch sends the " +
			"change to the agent in the caller's name and waits for the answer even if the client disconnects. Outcome " +
			"refused includes the agent's reason. A session that nobody serves this way, or that the caller may not see, " +
			"answers 409 AGENT_NO_ANSWER with cause no_responder. An unconfigured or failed relay is 503 " +
			"STREAM_UNAVAILABLE. " +
			"Model and thinking hold the new value, one of the values that the live view lists. They serve the sessions " +
			"whose settings in the live view carry settable; a person changes those of any other session with a message. " +
			"Dispatch waits up to " +
			core.CountInWords(core.WholeDurationUnits(time.Duration(contracts.AgentStreamInterruptAnswerMS)*time.Millisecond, time.Second), "second") +
			". Outcome set means that the agent took the change, and the live view shows the new value when the agent " +
			"reports it. With no answer in time it is 409 AGENT_NO_ANSWER with cause timeout, and the setting may still " +
			"change. Dispatch stores nothing. " +
			"Take_back_turn holds cursor, the takeBackCursor of a message in the live view, and seq, the highest seq that " +
			"the caller's view has. The message and everything after it leave the agent's conversation. What the agent " +
			"changed or sent stays. When somebody else wrote after seq, nothing is taken back. The agent first stops the " +
			"turn that runs, also when the outcome is refused later. Dispatch waits up to " +
			core.CountInWords(core.WholeDurationUnits(takeBackWait, time.Second), "second") +
			". Outcome taken_back means that the message is out of the conversation, and the live view starts again " +
			"without it. With no answer in time it is 409 AGENT_NO_ANSWER with cause timeout, and the message may still " +
			"be taken back. Dispatch marks the messages that left the conversation as withdrawn, and with taken_back a " +
			"reason says that it could not.",
		Handler:     (&Server{Server: s}).changeAgent,
		GoingExempt: "the change belongs to the live view, not the command bar's graph operations",
		Resource:    "agents", Kind: core.KindItemForAPI, Key: "{session_id}",
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: agentChangeInput{}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: agentSettingResponse{},
			Also:     []core.RouteAnswer{{Status: http.StatusOK, Body: agentTakeBackResponse{}}},
			Refusals: []core.RouteAnswer{{Status: http.StatusConflict, Body: agentInterruptNoAnswerResponse{}}},
		},
		Scope: core.ScopeSessionForAPI, SessionPath: "session_id",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			{Condition: apicode.InterruptSessionNotUUID, Code: apicode.SessionIDInput},
			{Condition: apicode.AgentChangeInvalid, Code: apicode.InvalidBody},
			{Condition: apicode.InterruptUnanswered, Code: apicode.AgentNoAnswer},
			{Condition: apicode.InterruptUnavailable, Code: apicode.StreamUnavailable},
		},
		RefusalForm: core.RefusalProblem,
	}
})
