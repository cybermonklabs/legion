package api

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/workflow", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath, Read: readNoHistory,
		Description: "Read one issue's selected plan, current custody, attempts, launches, report evidence, applicable check states, recorded delivery and open failure rounds in one database snapshot. " +
			"A task's ready field describes a new take. Its launch_ready field tells the holder whether the current attempt still meets the input requirements for confirmation at the returned readiness revision.",
		Handler: s.getIssueWorkflow, Resource: "workflow", Kind: kindSingleton,
		Shape:     routeShape{Status: http.StatusOK, Response: report.IssueWorkflowSnapshot{}},
		NoCommand: "program-only:task-workflow",
	}
})
