package conversations

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPatch, Pattern: "/agents/{session_id}/settings", Caller: routing.Caller{Kind: routing.CallerPerson},
		Versions: routing.OnlyV2, Sight: routing.SightOpenOnly,
		Description: "A person changes one setting of an agent, its model or its thinking level, under the same caller rules as " +
			"sending the session a message. The body holds exactly one of model and thinking, with the new value, one of " +
			"the values that the live view lists. A body that names both, names another member or gives an empty value, " +
			"and a session_id that is no session id, are 400 INVALID_INPUT. The change serves the sessions whose settings in the live view carry settable; a " +
			"person changes those of any other session with a message, and here it answers 409 AGENT_NO_ANSWER with " +
			"cause no_responder, as for a session that the caller may not see. Dispatch sends the change to the agent in " +
			"the caller's name and waits up to " +
			core.CountInWords(core.WholeDurationUnits(time.Duration(contracts.AgentStreamInterruptAnswerMS)*time.Millisecond, time.Second), "second") +
			" for the answer, even if the client disconnects. Outcome set, with setting and value, means that the agent " +
			"took the change, and the live view shows the new value when the agent reports it. Outcome refused includes " +
			"the agent's reason, and nothing changed. With no answer in time it is 409 AGENT_NO_ANSWER with cause " +
			"timeout, and the setting may still change. An unconfigured or failed relay is 503 STREAM_UNAVAILABLE. " +
			"Dispatch stores nothing.",
		Handler:     (&Server{Server: s}).changeAgentSetting,
		GoingExempt: "the change belongs to the live view, not the command bar's graph operations",
		Resource:    "settings", Kind: routing.KindSingleton,
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: agentSettingInput{}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: agentSettingChangeResponse{},
			Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: agentInterruptNoAnswerResponse{}}},
		},
		Scope: routing.ScopeSession, SessionPath: "session_id",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.ValueInvalidRefusal,
			{Condition: apicode.InterruptUnanswered, Code: apicode.AgentNoAnswer},
			{Condition: apicode.InterruptUnavailable, Code: apicode.StreamUnavailable},
		},
	}
})
