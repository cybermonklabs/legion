package api

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/runs/{run}/launches/{number}", Caller: callerRule{Kind: callerReportDaemon}, Versions: onlyV2,
		Sight: sightPath,
		Description: "Confirm the current task attempt's launch for its team, or bind a projected step run. Only the issue's proven daemon writes it. " +
			"A task confirmation sends team_run and binding_id and records the attempt's placement. A later write can bind its worker session. " +
			"A projected step run sends session, its positive start ordinal and binding_id. Launch numbers increase within a run. " +
			"A downgrade seal consumes its exact launch number. A task can confirm the next number once every preceding number is accounted for.",
		Handler: s.putRunLaunch, Resource: "launches", Kind: kindItem, Key: "{run}/{number}",
		Body: requestBody{Kind: bodyJSON, Type: report.Binding{}}, Shape: routeShape{Status: http.StatusOK, Response: report.Confirmation{}},
		Scope: scopeProject, ProjectOf: projectPathIssue, NoRequestKey: true, NoCommand: "program-only:run-launch",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal, issueClosedRefusal,
			runReportInputRefusal, runReportForbiddenRefusal, runReportMissingRefusal, runReportConflictRefusal},
	}
})
