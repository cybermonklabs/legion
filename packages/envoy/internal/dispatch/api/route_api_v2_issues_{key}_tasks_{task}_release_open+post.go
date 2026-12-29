package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerReadsTaskInputs, store.OwnerReadsTaskWorkflow, store.OwnerReadsPlanGraph},
		Method:     http.MethodPost, Pattern: "/issues/{key}/tasks/{task}/release/open", Caller: callerRule{Kind: callerTaskRelease}, Versions: onlyV2,
		Sight: sightPath, Scope: scopeProject, ProjectOf: projectPathIssue,
		Description: "Open a closed task for a fresh take using its standing release ID, as a signed-in person or as its executing team's proven daemon. " +
			"The executing daemon sends the team run and each confirmed launch with its binding ID after the work ends. " +
			"A signed-in person who verifies that the executing daemon and task processes have stopped sends the team run and launch identities with verified_team_stop. " +
			"For an untaken selected task, the issue's own proven daemon or a signed-in person sends an empty launch list and omits the team run.",
		Handler: s.openTask, Resource: "open", Kind: kindSingleton, Key: "{task}",
		Body:         requestBody{Kind: bodyJSON, Type: report.TaskOpenInput{}},
		Shape:        routeShape{Status: http.StatusOK, Response: report.TaskRelease{}},
		NoRequestKey: true, NoCommand: "program-only:task-workflow",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal, runReportInputRefusal, runReportForbiddenRefusal,
			runReportMissingRefusal, runReportConflictRefusal},
	}
})
