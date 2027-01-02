// Package issuecalls declares the calls about one issue that only Dispatch's own programs make.
package issuecalls

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("issuecalls", routing.Policy{Versions: routing.OnlyInternal})

// Workflow is the read of everything that the workflow knows about one issue.
var Workflow = routing.Declare(Operations, routing.Operation[WorkflowInput, WorkflowAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/issues/{key}/workflow",
		Description: "Read one issue's selected plan, current custody, attempts, launches, report evidence, " +
			"applicable check states, recorded delivery, open failure rounds, approval basis and exact asks and waits in one database snapshot. " +
			"A task's ready field describes a new take. Its launch_ready field tells the holder whether the current attempt still meets the input requirements for confirmation at the returned readiness revision. " +
			"A historical run that an agent of a private project recorded is left out of the attempts for a caller who cannot see that project, and step.attempt counts the runs that are left. " +
			"The authenticated person or proven session sees only the notices it can receive.",
	},
	Policy: routing.Policy{
		Programs: []routing.Program{routing.LegionDaemon, routing.LegionTool},
		Resource: "workflow", Kind: routing.KindSingleton,
		Caller:   routing.Caller{Kind: routing.CallerSignedIn},
		Sight:    routing.SightPath,
		Read:     core.ReadNoHistory,
		Refusals: core.StoredVersionRefusals(core.SelectedPlanRefusals(core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal)...),
	},
})

// WorkflowInput names the issue, and how its caller returns a task.
type WorkflowInput struct {
	Key        string `path:"key"`
	TaskReturn string `header:"Legion-Task-Return" doc:"grouped says that the caller returns a task with an explicit Return. For any other proven daemon, ready can also offer settled failed work for an ordinary take."`
}

// WorkflowAnswer is the issue's workflow.
type WorkflowAnswer struct {
	Vary []string `header:"Vary" doc:"The request headers that the answer depends on."`
	Body legionkit.IssueWorkflowSnapshot
}
