package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/workflow", Auth: authAny, Versions: onlyV2,
		Sight: sightPath, Read: readNoHistory,
		Description: "Read one issue's selected plan, current custody, attempts, launches, report evidence, applicable check states, recorded delivery and open failure rounds in one database snapshot.",
		Handler:     s.getIssueWorkflow, Resource: "workflow", Kind: kindSingleton,
		Shape:     routeShape{Status: http.StatusOK, Response: issueWorkflowSnapshot{}},
		NoCommand: "program-only:task-workflow",
	}
})
