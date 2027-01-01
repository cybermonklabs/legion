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
		Method: http.MethodPatch, Pattern: "/agents/{session_id}", Caller: core.CallerRule{Kind: core.CallerOwnSessionForAPI},
		Versions: core.OnlyV2ForAPI, Sight: core.SightOwnForAPI,
		Description: "Change one thing of an agent's session: the body names exactly one change, held_messages, model or " +
			"thinking. The change held_messages, {count, reason}, beside actor, is the report of the session's own program: how many messages the " +
			"session holds because its own message records do not answer, and why. count is 0 or more, and reason, " +
			"record_unsaved, comes with a count above 0 alone. The report states the whole value, so a count of 0 " +
			"clears it, and a report of the stored value writes nothing. GET /api/v1/agents, GET /api/v2/agents and " +
			"both routes of agent states show it as held_messages; nothing that decides a delivery reads it. Only the " +
			"session itself reports its held messages: a credential that proves no session names it in actor (400 " +
			"ACTOR_KIND otherwise), and another session and a person are 403 SESSION_SCOPE. So is a credential that " +
			"proves no session where a project of the session records proven sessions: the project Dispatch's record of " +
			"the session places it in, one that a credential of the session listed, or one that it wrote in. Each " +
			"refusal writes nothing. A body that names no change, two changes or a member the route does not take, a count that is " +
			"missing, below 0 or above 2147483647, a count above 0 without a reason Dispatch knows, and a count of 0 " +
			"with a reason are 400 INVALID_BODY. Answers 200 {outcome: set, held_messages}, with the value as it is " +
			"now stored. 503 SESSION_UNRECORDED where Dispatch holds no record of the session, which it makes at the " +
			"session's use and which this change never makes: send it again. A session_id that is no session id is " +
			"400 INVALID_SESSION_ID. " +
			"The changes model and thinking give the agent a new model or thinking level, one of the values that the " +
			"live view lists. They take a person's sign-in, or a credential that holds the person scope and proves no " +
			"other session: another session is 403 SESSION_SCOPE, a credential without the person scope 403 " +
			"OAUTH_SCOPE_REQUIRED, and a restricted member 403 RESTRICTED_MEMBER. An empty value, or actor beside " +
			"the change, is 400 INVALID_BODY, and a session_id that is no UUID 400 SESSION_ID_INPUT. They reach the " +
			"sessions whose settings in the live view carry " +
			"settable; a person changes those of any other session with a message, and here it answers 409 " +
			"AGENT_NO_ANSWER with cause no_responder, as for a session that the caller may not see. " +
			"Dispatch sends the change to the agent in the caller's name and waits up to " +
			core.CountInWords(core.WholeDurationUnits(time.Duration(contracts.AgentStreamInterruptAnswerMS)*time.Millisecond, time.Second), "second") +
			" for the answer, even if the client disconnects. Outcome set means that the agent took the change, and the " +
			"live view shows the new value when the agent reports it. Outcome refused includes the agent's reason, and " +
			"nothing changed. With no answer in time it is 409 AGENT_NO_ANSWER with cause timeout, and the setting may " +
			"still change. An unconfigured or failed relay is 503 STREAM_UNAVAILABLE. Dispatch stores neither.",
		Handler:     (&Server{Server: s}).changeAgent,
		GoingExempt: "a session reports its held messages itself, and a setting belongs to the live view, not the command bar's graph operations",
		Resource:    "agents", Kind: core.KindItemForAPI, Key: "{session_id}",
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: agentChangeInput{}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: agentSettingResponse{},
			Refusals: []core.RouteAnswer{{Status: http.StatusConflict, Body: agentInterruptNoAnswerResponse{}}},
		},
		Scope: core.ScopeSessionForAPI, SessionPath: "session_id",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.SessionIDMalformedRefusal, core.NamedSessionNotTheSessionRefusal,
			heldReportUnprovenRefusal, heldReportInvalidRefusal, heldReportUnrecordedRefusal,
			{Condition: apicode.SettingInvalid, Code: apicode.InvalidBody},
			{Condition: apicode.SettingWithoutPersonScope, Code: apicode.OAuthScopeRequired},
			{Condition: apicode.SettingByRestrictedMember, Code: apicode.RestrictedMember},
			{Condition: apicode.InterruptSessionNotUUID, Code: apicode.SessionIDInput},
			{Condition: apicode.InterruptUnanswered, Code: apicode.AgentNoAnswer},
			{Condition: apicode.InterruptUnavailable, Code: apicode.StreamUnavailable},
		},
		RefusalForm: core.RefusalProblem,
	}
})
