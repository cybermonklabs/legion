package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/workflow", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath, Read: readNoHistory,
		Description: "Read one issue's selected plan, current custody, attempts, launches, report evidence, " +
			"applicable check states, recorded delivery, open failure rounds, approval basis and exact asks and waits in one database snapshot. " +
			"A task's ready field describes a new take. Its launch_ready field tells the holder whether the current attempt still meets the input requirements for confirmation at the returned readiness revision. " +
			"The authenticated person or proven session sees only the notices it can receive. " +
			"Dispatch-Trees: 1 adds display trees beside the stored text of the returned asks, answers, resolutions and reviews, " +
			"field_trees beside an attempt's report, as the run report read does, and text_tree and role_prompt_tree beside the text and " +
			"role_prompt of the plan's tasks and of each attempt's definition.",
		Handler: s.getIssueWorkflow, Resource: "workflow", Kind: kindSingleton,
		Shape:     routeShape{Status: http.StatusOK, Response: issueWorkflowRead{}},
		NoCommand: "program-only:task-workflow",
	}
})
