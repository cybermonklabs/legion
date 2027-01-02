package legion

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/workflow", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionDaemon, core.LegionTool}},
		Sight:    routing.SightPath, Read: core.ReadNoHistory,
		Description: "Read one issue's selected plan, current custody, attempts, launches, report evidence, " +
			"applicable check states, recorded delivery, open failure rounds, approval basis and exact asks and waits in one database snapshot. " +
			"A task's ready field describes a new take. Its launch_ready field tells the holder whether the current attempt still meets the input requirements for confirmation at the returned readiness revision. " +
			"Daemons sending Legion-Task-Return: grouped use an explicit Return. For other proven daemons, ready can also offer settled failed work for an ordinary take. " +
			"A historical run that an agent of a private project recorded is left out of the attempts for a caller who cannot see that project, and step.attempt counts the runs that are left. " +
			"A pull request that the caller may not see is left out whole, with each commit, check, failure and merge that only it accounts for. The states stay, also where that pull request decided them. " +
			"A project's proven daemon still reads such a pull request for a task that it runs, marked hidden_from_project, without its author, head repository and readiness. " +
			"The authenticated person or proven session sees only the notices it can receive. " +
			"Dispatch-Trees: 1 adds display trees beside the stored text of the returned asks, answers, resolutions and reviews, " +
			"field_trees beside an attempt's report, as the run report read does, and text_tree and role_prompt_tree beside the text and " +
			"role_prompt of the plan's tasks and of each attempt's definition.",
		Handler: (&Server{Server: s}).getIssueWorkflow, Resource: "workflow", Kind: routing.KindSingleton,
		Shape:     core.RouteShape{Status: http.StatusOK, Response: IssueWorkflowRead{}},
		NoCommand: "program-only:task-workflow",
		Refusals:  core.StoredVersionRefusals(core.SelectedPlanRefusals(core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal)...),
	}
})
