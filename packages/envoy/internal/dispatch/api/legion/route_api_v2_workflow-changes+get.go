package legion

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/workflow-changes", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:    routing.SightFiltered,
		Resource: "workflow-changes", Kind: routing.KindReport, Read: core.ReadNoHistory,
		Description: "The writes of issues' plans and of runs of their acceptance steps in a UTC day, oldest first by the " +
			"time of the write, then by kind and node: each write's node (the plan's or the run's id), kind " +
			"(plan or acceptance), issue, and changed_at, the time Dispatch stamped the write with. A plan or a run written twice " +
			"that day, such as a run's start and its end, answers one row for each write. For an acceptance that an agent " +
			"team made of a task, the rows are its start and its end alone. A run of any other role is " +
			"left out, and so are the writes of an issue whose project the caller does not see and a run that an agent of " +
			"such a project recorded. A write of a plan or of a step record appends no " +
			"event of the issue, so this read is where its time is read. day is the UTC date, YYYY-MM-DD; a missing day or one that " +
			"is no date is 400 INVALID_QUERY.",
		Handler:     (&Server{Server: s}).getWorkflowChanges,
		Query:       workflowChangesQuery{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: workflowChangesV2{}},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, {Condition: apicode.WorkflowChangesDayInvalid, Code: apicode.InvalidQuery}},
		RefusalForm: routing.RefusalProblem,
	}
})
