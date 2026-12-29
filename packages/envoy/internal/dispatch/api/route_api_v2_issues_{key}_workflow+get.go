package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerReadsTaskInputs, store.OwnerReadsTaskWorkflow},
		Method:     http.MethodGet, Pattern: "/issues/{key}/workflow", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath, Read: readNoHistory,
		Description: "Read one issue's selected plan, current custody, attempts, launches, report evidence, " +
			"applicable check states, recorded delivery, open failure rounds, approval basis and exact asks and waits in one database snapshot. " +
			"A task's ready field describes a new take. Its launch_ready field tells the holder whether the current attempt still meets the input requirements for confirmation at the returned readiness revision. " +
			"The authenticated person or proven session sees only the notices it can receive. " +
			"Hidden pull requests and their structured evidence are omitted without changing task state. " +
			"A proven project daemon receives bounded launch and delivery addresses for its tasks with hidden_from_project set on each hidden pull entry. It also receives the state of their checks and each failed check that those tasks repair. " +
			"A hidden opening pull keeps an opening_github_reference with kind pull_request and no repository or number. " +
			"Dispatch-Trees: 1 adds display trees beside the stored text of the returned asks, answers, resolutions and reviews.",
		Handler: s.getIssueWorkflow, Resource: "workflow", Kind: kindSingleton,
		Shape:     routeShape{Status: http.StatusOK, Response: issueWorkflowRead{}},
		NoCommand: "program-only:task-workflow",
	}
})
