package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/workflow", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath, Read: readNoHistory,
		OwnerRules: []store.OwnerRule{store.OwnerReadsIssueEligibility},
		Description: "Read one issue's selected plan, current custody, attempts, launches, report evidence, " +
			"applicable check states, recorded delivery, open failure rounds, approval basis and exact asks and waits in one database snapshot. " +
			"A task's ready field describes a new take. Its launch_ready field tells the holder whether the current attempt still meets the input requirements for confirmation at the returned readiness revision. " +
			"The authenticated person or proven session sees only the notices it can receive. " +
			"Dispatch-Trees: 1 adds display trees beside the stored text of the returned asks, answers, resolutions and reviews.",
		Handler: s.getIssueWorkflow, Resource: "workflow", Kind: kindSingleton,
		Shape:     routeShape{Status: http.StatusOK, Response: issueWorkflowRead{}},
		NoCommand: "program-only:task-workflow",
	}
})
