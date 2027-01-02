package conversations

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/agents/{session_id}/rewinds", Caller: routing.Caller{Kind: routing.CallerPerson},
		Versions: routing.OnlyV2, Sight: routing.SightOpenOnly,
		Description: "Ask an agent to take back a message, under the same caller rules as sending the session a message. The " +
			"message and everything after it leave the agent's conversation. What the agent changed or sent stays. The " +
			"route serves the messages that carry takeBackCursor in the live view, and cursor is that value. seq is the " +
			"highest seq that the caller's view has: when somebody else wrote after it, nothing is taken back. The " +
			"agent first stops the turn that runs, also when the outcome is refused later. Dispatch sends the request in " +
			"the caller's name and waits up to " + core.CountInWords(core.WholeDurationUnits(takeBackWait, time.Second), "second") +
			" for the answer, even if the client disconnects. Outcome taken_back means that the message is out of the " +
			"conversation, and the live view starts again without it. Outcome refused includes the reason. A session_id that is not a session's UUID, an empty cursor, " +
			"a seq below 1 and a member the route does not take are 400 INVALID_INPUT, and a cursor longer than its bound is " +
			"400 CAP_EXCEEDED; nothing is sent. A session that nobody serves this way, or that the caller may not see, " +
			"answers 409 AGENT_NO_ANSWER with cause no_responder. With no answer in time it is 409 AGENT_NO_ANSWER with " +
			"cause timeout, and the message may still be taken back. An unconfigured or failed relay is 503 " +
			"STREAM_UNAVAILABLE. Dispatch marks the messages that left the conversation as withdrawn before it answers " +
			"taken_back. When it cannot store the marks, it answers 500, and a retry under the same Idempotency-Key marks " +
			"them without asking the agent again.",
		Recovery:    core.RecoverableWrite[core.InterruptRecovery]{Write: (&Server{Server: s}).createAgentRewind, Replay: (&Server{Server: s}).replayAgentRewind, KeepsAnswer: true}.On(s),
		GoingExempt: "the take back belongs to the live view, not the command bar's graph operations",
		Resource:    "rewinds", Kind: routing.KindCollection,
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: agentRewindInput{}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: agentRewindResponse{},
			Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: agentInterruptNoAnswerResponse{}}},
		},
		Scope: routing.ScopeSession, SessionPath: "session_id",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.ValueInvalidRefusal, core.ValuePastBoundRefusal,
			{Condition: apicode.InterruptUnanswered, Code: apicode.AgentNoAnswer},
			{Condition: apicode.InterruptUnavailable, Code: apicode.StreamUnavailable},
		},
	}
})
