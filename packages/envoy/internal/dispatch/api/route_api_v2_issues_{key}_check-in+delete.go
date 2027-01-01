package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/issues/{key}/check-in", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Remove the issue's check-in: its owner alone (403 CHECK_IN_NOT_OWNER), with a person's credential. The " +
			"check-in keeps its row as removed, so its reminders stay in its thread, and a person may turn on a new one. " +
			"Answers 200 the removed check-in and appends one check_in.changed (removed). 404 CHECK_IN_NOT_FOUND for an " +
			"issue with no check-in; 404 ISSUE_NOT_FOUND for an issue that does not exist or that the caller may not read.",
		Going:    goingapi.Declared{Row: "Remove the agent check-in from", Example: "turn off the agent check-in on this"},
		Handler:  (&server{Server: s}).deleteCheckIn,
		Resource: "check-in", Kind: core.KindSingletonForAPI,
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: core.ActorInput{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusOK, Response: checkInView{}},
		Going: goingapi.Declared{Row: "Remove the check-in of", Example: "stop the check-ins on this issue"},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI, HidesRow: missingCheckInIssue,
		NoCommand: "program-only:check-ins",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, documentkit.IssueMissingRefusal, checkInNotOwnerRefusal, checkInMissingRefusal,
		},
	}
})
