package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPatch, Pattern: "/agents/{session_id}", Caller: core.CallerRule{Kind: core.CallerNamedSessionForAPI, Refusal: apicode.ActorSessionMismatch},
		Versions: core.OnlyV2ForAPI, Sight: core.SightOwnForAPI,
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
			"refusal writes nothing. A body that names no change, a count that is " +
			"missing, below 0 or above 2147483647, a count above 0 without a reason Dispatch knows, a count of 0 " +
			"with a reason, and a session_id that is no session id are 400 INVALID_INPUT. Answers 200 {outcome: set, held_messages}, with the value as it is " +
			"now stored. 503 SESSION_UNRECORDED where Dispatch holds no record of the session, which it makes at the " +
			"session's use and which this change never makes: send it again. " +
			routing.AlwaysRefuses("an undeclared member", "the body", apicode.InvalidInput) + " " +
			routing.AlwaysRefuses("an undeclared member", "held_messages", apicode.InvalidInput),
		Handler:  (&Server{Server: s}).changeAgent,
		Resource: "agents", Kind: core.KindItemForAPI, Key: "{session_id}",
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: agentChangeInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: agentSettingResponse{}},
		Scope: core.ScopeSessionForAPI, SessionPath: "session_id",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.ActingSessionMismatchRefusal, core.ValueInvalidRefusal,
			heldReportUnrecordedRefusal,
		},
	}
})
