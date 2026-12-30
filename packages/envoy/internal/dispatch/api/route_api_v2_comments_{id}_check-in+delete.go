package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/comments/{id}/check-in", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Remove the check-in of the comment thread that holds {id}: its owner alone (403 CHECK_IN_NOT_OWNER), with a " +
			"person's credential. The check-in keeps its row as removed, so its reminders stay in the thread, and a person may " +
			"turn on a new one. Answers 200 the removed check-in and appends one check_in.changed (removed). 404 " +
			"CHECK_IN_NOT_FOUND for a thread with no check-in; 404 COMMENT_NOT_FOUND for an id no comment has, or a comment the " +
			"caller may not read.",
		Handler:  (&server{Server: s}).deleteCheckIn,
		Resource: "check-in", Kind: core.KindSingletonForAPI,
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: core.ActorInput{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusOK, Response: checkInView{}},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathCommentForAPI, HidesRow: missingCommentV2,
		IDs:       v2CommentIDs(),
		NoCommand: "program-only:check-ins",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, commentMissingRefusal, checkInNotOwnerRefusal, checkInMissingRefusal,
		},
	}
})
