package checkins

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/issues/{key}/check-in", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Remove the issue's check-in: its owner alone (403 CHECK_IN_NOT_OWNER), with a person's credential. The " +
			"check-in keeps its row as removed, so its reminders stay in its thread, and a person may turn on a new one. " +
			"Answers 200 the removed check-in and appends one check_in.changed (removed). 404 CHECK_IN_NOT_FOUND for an " +
			"issue with no check-in; 404 ISSUE_NOT_FOUND for an issue that does not exist or that the caller may not read.",
		Going:    goingapi.Declared{Row: "Remove the agent check-in from", Example: "turn off the agent check-in on this"},
		Handler:  (&Server{Server: s}).deleteCheckIn,
		Resource: "check-in", Kind: routing.KindSingleton,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: core.ActorInput{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusOK, Response: checkInView{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue, HidesRow: missingCheckInIssue,
		NoCommand: "program-only:check-ins",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, documentkit.IssueMissingRefusal, checkInNotOwnerRefusal, checkInMissingRefusal,
		},
	}
})
