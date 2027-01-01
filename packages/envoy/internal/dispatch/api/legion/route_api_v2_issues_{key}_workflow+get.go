package legion

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/workflow", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionDaemon, core.LegionTool}},
		Sight:    core.SightPathForAPI, Read: core.ReadNoHistory,
		Description: "Read one issue's selected plan, current custody, attempts, launches, report evidence, " +
			"applicable check states, recorded delivery, open failure rounds, approval basis and exact asks and waits in one database snapshot. " +
			"A task's ready field describes a new take. Its launch_ready field tells the holder whether the current attempt still meets the input requirements for confirmation at the returned readiness revision. " +
			"After that snapshot, Dispatch reads the issue's Verification again to set the ready field of a generated production task. The task is ready only while the Verification version that verified close reads (the approved version, or the live text while no approval is needed) lists an after_merge or default_branch check that names no ci_check. While Dispatch cannot read the Verification, the task is not ready. The next read tries again. " +
			"A historical run that an agent of a private project recorded is left out of the attempts for a caller who cannot see that project, and step.attempt counts the runs that are left. " +
			"The authenticated person or proven session sees only the notices it can receive. " +
			"Dispatch-Trees: 1 adds display trees beside the stored text of the returned asks, answers, resolutions and reviews, " +
			"field_trees beside an attempt's report, as the run report read does, and text_tree and role_prompt_tree beside the text and " +
			"role_prompt of the plan's tasks and of each attempt's definition.",
		Handler: (&Server{Server: s}).getIssueWorkflow, Resource: "workflow", Kind: core.KindSingletonForAPI,
		Shape:     core.RouteShape{Status: http.StatusOK, Response: IssueWorkflowRead{}},
		NoCommand: "program-only:task-workflow",
		Refusals:  core.StoredVersionRefusals(core.SelectedPlanRefusals(core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal)...),
	}
})
