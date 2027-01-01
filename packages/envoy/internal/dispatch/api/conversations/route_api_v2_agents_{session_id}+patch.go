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
		Description: "Change an agent: one of its settings, its model or its thinking level, or take its conversation " +
			"back from a message, under the same caller rules as sending the session a message. One request makes one " +
			"change: a body that asks to change a setting and to take back is 400 INVALID_BODY, and nothing changes. " +
			"A change of a setting holds exactly one of model and thinking, with the new value, one of the values that " +
			"the live view lists. A body that names neither, names both, names another member or gives an empty value " +
			"is 400 SETTING_INPUT. The route serves the sessions whose settings in the live view carry settable; a " +
			"person changes those of any other session with a message. Dispatch waits up to " +
			core.CountInWords(core.WholeDurationUnits(time.Duration(contracts.AgentStreamInterruptAnswerMS)*time.Millisecond, time.Second), "second") +
			" for the answer. Outcome set means that the agent took the change, and the live view shows the new value " +
			"when the agent reports it; with no answer in time the setting may still change. A take back holds " +
			"take_back_turn, the takeBackCursor of a message in the live view, and seq, the highest seq that the " +
			"caller's view has; anything else is 400 REWIND_INPUT. The message and everything after it leave the " +
			"agent's conversation. What the agent changed or sent stays. When somebody else wrote after seq, nothing " +
			"is taken back. The agent first stops the turn that runs, also when the outcome is refused later. " +
			"Dispatch waits up to " + core.CountInWords(core.WholeDurationUnits(takeBackWait, time.Second), "second") +
			" for the answer. Outcome taken_back means that the message is out of the conversation, and the live view " +
			"starts again without it; with no answer in time the message may still be taken back. The same " +
			"take_back_turn sent again takes nothing more back. Dispatch marks the messages that left the " +
			"conversation as withdrawn, and with taken_back a reason says that it could not. For both, Dispatch sends " +
			"the change in the caller's name and waits even if the client disconnects. Outcome refused includes the " +
			"agent's reason. A session that nobody serves this way, or that the caller may not see, answers 409 " +
			"AGENT_NO_ANSWER with cause no_responder; with no answer in time it is 409 AGENT_NO_ANSWER with cause " +
			"timeout. An unconfigured or failed relay is 503 STREAM_UNAVAILABLE.",
		Handler:     (&Server{Server: s}).changeAgent,
		GoingExempt: "the change belongs to the live view, not the command bar's graph operations",
		Resource:    "agents", Kind: core.KindItemForAPI, Key: "{session_id}",
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: agentChangeInput{}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: agentChangeResponse{},
			Refusals: []core.RouteAnswer{{Status: http.StatusConflict, Body: agentInterruptNoAnswerResponse{}}},
		},
		Scope: core.ScopeSessionForAPI, SessionPath: "session_id",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			{Condition: apicode.InterruptSessionNotUUID, Code: apicode.SessionIDInput},
			{Condition: apicode.SettingInvalid, Code: apicode.SettingInput},
			{Condition: apicode.RewindInvalid, Code: apicode.RewindInput},
			{Condition: apicode.AgentChangesTogether, Code: apicode.InvalidBody},
			{Condition: apicode.InterruptUnanswered, Code: apicode.AgentNoAnswer},
			{Condition: apicode.InterruptUnavailable, Code: apicode.StreamUnavailable},
		},
		RefusalForm: core.RefusalProblem,
	}
})
