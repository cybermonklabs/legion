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
		Method: http.MethodPost, Pattern: "/agents/{session_id}/interrupts", Caller: routing.Caller{Kind: routing.CallerPerson},
		Sight: routing.SightOpenOnly,
		Description: "Stop the turn named by turn_id under the same caller rules as sending the session a message. " +
			"Answers 200 with the turn_id and outcome. A stopped answer includes withdrawn, the IDs of the recorded " +
			"withdrawals, possibly empty. A cannot_stop answer includes the session's reason. A session with no " +
			"responder, a timed-out answer or an invalid answer is 409 AGENT_NO_ANSWER with cause no_responder, " +
			"timeout or unreadable, respectively: no_responder when no session listened or the caller may not see the session when the stop is sent, so nothing stopped, " +
			"timeout when the session did not answer in time, and unreadable when it answered with a frame the " +
			"route cannot read. Dispatch asks again after the wait whether the caller may see the session. A caller who " +
			"no longer may gets no_responder, and there the turn may have stopped. On timeout, the turn may still stop, and the live view says so for timeout and " +
			"unreadable alike. While serving, Dispatch " +
			"accepts valid late answers for up to one minute after the timeout, without changing the HTTP answer, " +
			"and records their withdrawals. Shutdown cancels late collection and recording. An unconfigured or " +
			"failed relay is 503 STREAM_UNAVAILABLE." +
			"\n\n" +
			"The route requires a session UUID and the turn_id from the live view. Dispatch sends the stop " +
			"request for that turn on the session's core NATS control subject. It waits up to " +
			core.CountInWords(core.WholeDurationUnits(time.Duration(contracts.AgentStreamInterruptAnswerMS)*time.Millisecond, time.Second), "second") +
			" for a reply on a subject scoped to that session, even if an unkeyed client disconnects. A stop " +
			"that Dispatch admitted keeps that reply window during a graceful shutdown. Stop and replay do not " +
			"wait for the NATS connection lock or for the cleanup of the reply subscription past their own " +
			"deadlines.\n\n" +
			"withdrawn lists the messages whose marked attempt has its withdrawal recorded, in the order the " +
			"session reported them and without duplicates. Dispatch skips malformed IDs, unknown messages and " +
			"messages with no attempt it may mark. Each new withdrawal marks the message's newest attempt that " +
			"existed when Stop was pressed and that names that session or, when the message's target is a role " +
			"that session holds, is queued and names no session, never an attempt to another session, and " +
			"appends one quiet message.withdrawn receipt. A retry made after " +
			"the press stays unmarked, for an answer in time and for a late one. The press time is the " +
			"database's clock, which Dispatch reads beside the Stop request: the Stop does not wait for that " +
			"read. When a stopped answer names a withdrawal and that read fails or does not end by the Stop's " +
			"answer deadline of " +
			core.CountInWords(core.WholeDurationUnits(time.Duration(contracts.AgentStreamInterruptAnswerMS)*time.Millisecond, time.Second), "second") +
			", Dispatch answers 500 and records no withdrawal; for a late reply it records nothing and logs " +
			"record_error. To mark an attempt queued for a role, Dispatch reads the roles the session holds " +
			"from the Envoy listener, and reads them again while the listener does not answer, until half the " +
			"withdrawal write's deadline has passed. When that read fails, Dispatch still records each " +
			"withdrawal whose newest attempt that existed at the press and names that session is newer than " +
			"every attempt that existed then, is queued and names no session, when the message's target is a " +
			"role. Each other withdrawal of a message whose target is a role and which has such a queued " +
			"attempt stays unresolved, and Dispatch writes nothing for it. When one is unresolved, Dispatch " +
			"answers 503 ENVOY_UNAVAILABLE, whose error names the unresolved withdrawals and the recorded " +
			"ones; for a late reply it records the same and logs record_error. Dispatch commits these writes " +
			"before it answers 200 or that 503, also during a graceful shutdown. The receipt reaches the browser feed, and Dispatch does not " +
			"send it to Envoy. An attempt marked earlier is still in the answer and gets no new write.\n\n" +
			"nothing_to_stop changes nothing. 409 AGENT_NO_ANSWER does not cause a keyed retry. Dispatch cannot " +
			"recall a publish that is already in progress. Dispatch skips late collection if shutdown already " +
			"started. Shutdown cancels the late wait, a late withdrawal write and the registry lookup for a late " +
			"reply. The withdrawal write has its own deadline, and Dispatch logs late replies apart from the " +
			"HTTP result.",
		Recovery:    core.RecoverableWrite[core.InterruptRecovery]{Write: (&Server{Server: s}).createAgentInterrupt, Replay: (&Server{Server: s}).replayAgentInterrupt, KeepsAnswer: true}.On(s),
		GoingExempt: "the stop belongs to the live view, not the command bar's graph operations",
		Resource:    "interrupts", Kind: routing.KindCollection,
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: agentInterruptInput{}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: agentInterruptResponse{},
			Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: agentInterruptNoAnswerResponse{}}},
		},
		Scope: routing.ScopeSession, SessionPath: "session_id",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			{Condition: apicode.InterruptSessionNotUUID, Code: apicode.SessionIDInput},
			{Condition: apicode.InterruptTurnInvalid, Code: apicode.InterruptInput},
			{Condition: apicode.InterruptUnanswered, Code: apicode.AgentNoAnswer},
			{Condition: apicode.InterruptUnavailable, Code: apicode.StreamUnavailable},
			core.EnvoyUnreachableRefusal,
		},
	}
})
