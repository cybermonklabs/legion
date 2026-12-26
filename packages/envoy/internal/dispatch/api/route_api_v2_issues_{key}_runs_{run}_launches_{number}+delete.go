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
		Description: "Retire the exact launch as the issue's own proven daemon. Ordinary retirement answers {receipt} for an unretired launch with an accepted or applied report. " +
			"With cancel=true, retire the launch even if a report stands. The receipt stays unchanged and readable. " +
			"With downgrade=true, an unretired launch with an accepted report normally answers {receipt}. " +
			"If the daemon finds that report obsolete, it can supply its exact ID as obsolete_receipt to return it with a reason in the retirement transaction. " +
			"Downgrade retirement also returns any accepted report stranded by an earlier retirement. An absent launch is sealed against a later first bind. " +
			"A verified retirement or seal answers {retired:true}. The downgrade and cancel options are mutually exclusive. " +
			"With result=checkout_mismatch or result=workspace_unopenable, require X-Dispatch-Task-Binding for the exact launch and return the recorded result. " +
			"The result option cannot be combined with cancel or downgrade. " +
			"Ordinary retirement returns 404 for an absent launch and answers with the stored result or {} for a retired launch. " +
			"A retired launch cannot accept a new current report.",
		Handler: s.deleteRunLaunch, Resource: "launches", Kind: kindItem, Key: "{run}/{number}",
		Query: runLaunchRetirementQuery{}, Shape: routeShape{Status: http.StatusOK, Response: report.Retirement{}},
		Scope: scopeProject, ProjectOf: projectPathIssue, NoRequestKey: true, NoCommand: "program-only:run-launch",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal, runReportInputRefusal, runReportForbiddenRefusal, runReportMissingRefusal, runReportConflictRefusal},
	}
})
