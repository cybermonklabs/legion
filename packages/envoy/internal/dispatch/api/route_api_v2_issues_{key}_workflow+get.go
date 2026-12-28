package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/workflow", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath, Read: readNoHistory,
		Description: "Read one issue's selected plan, current custody, attempts, launches, report evidence, " +
			"applicable check states, recorded delivery, open failure rounds, approval basis and exact asks and waits in one database snapshot. " +
			"A task's ready field describes a new take. Its launch_ready field tells the holder whether the current attempt still meets the input requirements for confirmation at the returned readiness revision. " +
			"The authenticated person or proven session sees only the notices it can receive.",
		Handler: s.getIssueWorkflow, Resource: "workflow", Kind: kindSingleton,
		Shape:     routeShape{Status: http.StatusOK, Response: issueWorkflowSnapshot{}},
		NoCommand: "program-only:task-workflow",
	}
})
