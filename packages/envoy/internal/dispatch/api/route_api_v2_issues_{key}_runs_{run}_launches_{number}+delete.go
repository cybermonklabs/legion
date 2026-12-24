package api

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/issues/{key}/runs/{run}/launches/{number}", Auth: authBearer, Versions: onlyV2,
		Sight: sightPath,
		Description: "Retire the exact launch as the issue's own proven daemon. If the launch already has an accepted or applied report, " +
			"answer {receipt} without retiring it. With cancel=true, retire it even if a report stands; the receipt stays unchanged and readable. " +
			"When retired, answer {}. A retired launch cannot accept a new report.",
		Handler: s.deleteRunLaunch, Resource: "launches", Kind: kindItem, Key: "{run}/{number}",
		Query: runLaunchRetirementQuery{}, Shape: routeShape{Status: http.StatusOK, Response: report.Retirement{}},
		Scope: scopeProject, ProjectOf: projectPathIssue, NoRequestKey: true, NoCommand: "program-only:run-launch",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal, runReportInputRefusal, runReportForbiddenRefusal, runReportMissingRefusal},
	}
})
