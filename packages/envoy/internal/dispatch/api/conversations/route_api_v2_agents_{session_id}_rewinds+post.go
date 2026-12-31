package conversations

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/agents/{session_id}/rewinds", Caller: core.CallerRule{Kind: core.CallerPersonForAPI},
		Versions: core.OnlyV2ForAPI, Sight: core.SightOpenOnlyForAPI,
		Description: "Ask an agent to take back a message, under the same caller rules as sending the session a message. The " +
			"message and everything after it leave the agent's conversation. What the agent changed or sent stays. The " +
			"route serves the messages that carry takeBackCursor in the live view, and cursor is that value. seq is the " +
			"highest seq that the caller's view has: when somebody else wrote after it, nothing is taken back. The " +
			"agent first stops the turn that runs, also when the outcome is refused later. Dispatch sends the request in " +
			"the caller's name and waits up to " + core.CountInWords(core.WholeDurationUnits(takeBackWait, time.Second), "second") +
			" for the answer, even if the client disconnects. Outcome taken_back means that the message is out of the " +
			"conversation, and the live view starts again without it. Outcome refused includes the reason. A session that " +
			"nobody serves this way, or that the caller may not see, answers 409 AGENT_NO_ANSWER with cause no_responder. With no answer in time it is 409 " +
			"AGENT_NO_ANSWER with cause timeout, and the message may still be taken back. An unconfigured or failed relay " +
			"is 503 STREAM_UNAVAILABLE. Dispatch marks the messages that left the conversation as withdrawn, and with taken_back a reason says that it could not.",
		Handler:     (&Server{Server: s}).createAgentRewind,
		GoingExempt: "the change belongs to the live view, not the command bar's graph operations",
		Resource:    "rewinds", Kind: core.KindCollectionForAPI,
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: agentRewindInput{}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: agentRewindResponse{},
			Refusals: []core.RouteAnswer{{Status: http.StatusConflict, Body: agentInterruptNoAnswerResponse{}}},
		},
		Scope: core.ScopeSessionForAPI, SessionPath: "session_id",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			{Condition: apicode.InterruptSessionNotUUID, Code: apicode.SessionIDInput},
			{Condition: apicode.RewindInvalid, Code: apicode.RewindInput},
			{Condition: apicode.InterruptUnanswered, Code: apicode.AgentNoAnswer},
			{Condition: apicode.InterruptUnavailable, Code: apicode.StreamUnavailable},
		},
		RefusalForm: core.RefusalProblem,
	}
})
