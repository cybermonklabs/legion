package api

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/runs/{run}/launches/{number}", Caller: callerRule{Kind: callerReportDaemon}, Versions: onlyV2,
		Sight: sightPath, OutsideTeam: OutsideTeamOfRun,
		Description: "Confirm a task launch as the attempt's executing daemon or bind a projected step run as the issue's daemon. " +
			"A task confirmation sends team_run and binding_id and records the attempt's placement. A later write can bind its worker session. " +
			"The report_write_route query marks a launch for durable report submission. A marked task confirmation returns that route. " +
			"A projected step run sends session, its positive start ordinal and binding_id. Launch numbers increase within a run. " +
			"A task confirmation can save the text of the task for the launch's worker, in task_text with the plan and the review inputs that it was written from. " +
			"Dispatch saves it only while the launch still has these inputs, and a saved text never changes: a later confirmation answers the saved text, also when it brings another one. " +
			"The task_text of each answer to a task confirmation is empty while the launch has no text. " +
			"A downgrade seal consumes its exact launch number. A task can confirm the next number once every preceding number is accounted for.",
		Handler: s.putRunLaunch, Resource: "launches", Kind: kindItem, Key: "{run}/{number}",
		Query: runLaunchBindingQuery{},
		Body:  requestBody{Kind: bodyJSON, Type: report.Binding{}}, BodyLimit: taskTextBodyLimit, Shape: routeShape{Status: http.StatusOK, Response: report.Confirmation{}},
		Scope: scopeProject, ProjectOf: projectPathIssue, NoRequestKey: true, NoCommand: "program-only:run-launch",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal, issueClosedRefusal,
			runReportInputRefusal, runReportForbiddenRefusal, runReportMissingRefusal, runReportConflictRefusal},
	}
})
