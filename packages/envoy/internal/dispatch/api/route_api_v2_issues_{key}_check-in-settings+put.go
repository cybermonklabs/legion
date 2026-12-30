package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/check-in-settings", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Set the issue's check-in prompt (1 to 4000 characters) and interval_hours (1, 2, 4, 12 or 24), else 400 " +
			"CHECK_IN_INPUT. Each owner of a check-in on the issue that is not removed may set them, with a person's credential; " +
			"anyone else is 403 CHECK_IN_NOT_OWNER. Every check-in of the issue keeps the start of its interval, so its next due " +
			"time moves with the interval. Appends one check_in.changed (settings) for each check-in of the issue that is not " +
			"removed, and answers 200 the settings. 404 ISSUE_NOT_FOUND for an issue that does not exist or that the caller may " +
			"not read.",
		Handler:  (&server{Server: s}).putCheckInSettings,
		Resource: "check-in-settings", Kind: core.KindSingletonForAPI,
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: checkInSettingsInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: checkInSettingsView{}},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI,
		NoCommand: "program-only:check-ins",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.IssueMissingRefusal, checkInInputRefusal, checkInNotOwnerRefusal,
		},
	}
})
