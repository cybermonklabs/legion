package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPatch, Pattern: "/agents/{session_id}", Caller: core.CallerRule{Kind: core.CallerNamedSessionForAPI},
		Versions: core.OnlyV2ForAPI, Sight: core.SightOwnForAPI,
		Description: "Change one thing of an agent's session: the body names exactly one change, beside actor. The " +
			"change held_messages, {count, reason}, is the report of the session's own program: how many messages the " +
			"session holds, and why. The reason record_unsaved, which the session's plugin reports, counts the messages " +
			"it holds because its own message records do not answer; turn_running, which a Claude Code session's " +
			"bridge reports, counts those it holds while its agent is busy in a turn. Dispatch stores a count for each " +
			"reason, and a report changes only the count of its own reason. count is 0 or more; a count above 0 takes " +
			"a reason. A count of 0 clears the count of the reason it names, or that of record_unsaved where it names " +
			"none, and a report of the stored count writes nothing. GET /api/v1/agents, GET /api/v2/agents and both " +
			"routes of agent states show one held_messages: record_unsaved's count where it is above 0, else " +
			"turn_running's; nothing that decides a delivery reads it. Only the " +
			"session itself reports its held messages: a credential that proves no session names it in actor (400 " +
			"ACTOR_KIND otherwise), and another session and a person are 403 SESSION_SCOPE. So is a credential that " +
			"proves no session where a project of the session records proven sessions: the project Dispatch's record of " +
			"the session places it in, one that a credential of the session listed, or one that it wrote in. Each " +
			"refusal writes nothing. A body that names no change or a member the route does not take, a count that is " +
			"missing, below 0 or above 2147483647, a reason Dispatch does not know, and a count above 0 without a reason " +
			"are 400 INVALID_BODY. Answers 200 {outcome: set, held_messages}, with the count and reason reported, as " +
			"now stored. 503 SESSION_UNRECORDED where Dispatch holds no record of the session, which it makes at the " +
			"session's use and which this change never makes: send it again. A session_id that is no session id is " +
			"400 INVALID_SESSION_ID.",
		Handler:  (&Server{Server: s}).changeAgent,
		Resource: "agents", Kind: core.KindItemForAPI, Key: "{session_id}",
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: agentChangeInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: agentSettingResponse{}},
		Scope: core.ScopeSessionForAPI, SessionPath: "session_id",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.SessionIDMalformedRefusal, core.NamedSessionNotTheSessionRefusal,
			heldReportUnprovenRefusal, heldReportInvalidRefusal, heldReportUnrecordedRefusal,
		},
		RefusalForm: core.RefusalProblem,
	}
})
