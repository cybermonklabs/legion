package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/workflow-changes", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		// The handler binds the caller's viewer itself (getWorkflowChanges, by the gate's one
		// read of it), and the path names no row.
		Sight:    sightFiltered,
		Resource: "workflow-changes", Kind: kindReport, Read: readNoHistory,
		Description: "The writes of issues' plans and of runs of their acceptance steps in a UTC day, oldest first by the " +
			"time of the write, then by kind and node: each write's workflow node (the plan's or the run's id), kind " +
			"(plan or acceptance), issue, and changed_at, the time Dispatch stamped the write with. A node written twice " +
			"that day, such as a run's start and its end, answers one row for each write. A run of any other role is " +
			"left out, and so are the writes of an issue whose project the caller does not see. Such a write appends no " +
			"event, so this read is where its time is read. day is the UTC date, YYYY-MM-DD; a missing day or one that " +
			"is no date is 400 INVALID_QUERY.",
		Handler:  s.getWorkflowChanges,
		Query:    workflowChangesQuery{},
		Shape:    routeShape{Status: http.StatusOK, Response: workflowChangesV2{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, {Condition: apicode.WorkflowChangesDayInvalid, Code: apicode.InvalidQuery}},
	}
})
