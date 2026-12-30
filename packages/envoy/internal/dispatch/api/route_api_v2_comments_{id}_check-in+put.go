package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/comments/{id}/check-in", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Turn on, change, pause or resume the check-in of the comment thread that holds {id}, a comment of an issue: " +
			"the named agent session gets the issue's prompt on the issue's schedule in the thread. A person's credential only. " +
			"With no check-in on the thread, the body names session_id and the write turns one on (201): prompt and interval_hours " +
			"seed the issue's settings only when the issue has none, else the issue keeps its own, and an issue with neither takes " +
			"the default prompt every 2 hours; the caller becomes its owner and takes part in the thread with nothing unread. " +
			"With a check-in on the thread, only its owner changes session_id or state (200): a resume starts a new interval from " +
			"now, an agent change keeps the interval's start. Another person's body that names session_id asks for a second " +
			"check-in on the thread, 409 CHECK_IN_EXISTS; any other body of theirs, such as state alone, is 403 " +
			"CHECK_IN_NOT_OWNER. session_id names a session Dispatch knows, as GET /api/v2/known-sessions answers, else 400 " +
			"CHECK_IN_INPUT. prompt or " +
			"interval_hours on a check-in that exists is 400 CHECK_IN_INPUT, since PUT /api/v2/issues/{key}/check-in-settings " +
			"changes them. Each change appends one check_in.changed (created, agent, paused or resumed); a body that changes " +
			"nothing writes nothing. 400 CHECK_IN_THREAD_KIND for an ask's thread, a document's comment or a thread with no first " +
			"comment. 404 COMMENT_NOT_FOUND for an id no comment has, or a comment the caller may not read.",
		Handler:  (&server{Server: s}).putCheckIn,
		Resource: "check-in", Kind: core.KindSingletonForAPI,
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: checkInInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: checkInView{}, Also: []core.RouteAnswer{{Status: http.StatusOK, Body: checkInView{}}}},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathCommentForAPI, HidesRow: missingCommentV2,
		IDs:       v2CommentIDs(),
		NoCommand: "program-only:check-ins",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, commentMissingRefusal, checkInThreadKindRefusal, checkInOffAnIssueRefusal,
			checkInInputRefusal, checkInNotOwnerRefusal, checkInExistsRefusal,
		},
	}
})
