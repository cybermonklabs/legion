package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/runs/{run}/launches/{number}", Caller: routing.Caller{Kind: routing.CallerReportDaemon}, Versions: routing.OnlyV2,
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionDaemon}},
		Sight:    routing.SightPath, FullMembersOnly: true, OutsideTeam: routing.OutsideTeamOfRun,
		Description: "Confirm a task launch as the attempt's executing daemon or bind a projected step run as the issue's daemon. " +
			"A task confirmation sends team_run and binding_id and records the attempt's placement. A later write can bind its worker session. " +
			"A new placement for a checking or implementation task explicitly assigned a pull request requires a signed event for its current head and base. A first confirmation of an imported prepared placement also requires that event. Retry HTTP 503 after Dispatch records the event or finishes applying a concurrent pull update. The confirmed placement keeps the repository and pull IDs across a repository rename. " +
			"Dispatch uses the repository ID from default-branch preparation when available, then the issue project's recorded repository ID. It confirms pull IDs from recorded observations in that repository. " +
			"A launch without that assignment can use a complete observation under its repository name if no newer complete observation under that name identifies a different repository. It can proceed without IDs where the placement and its evidence leave them unknown. " +
			"A placement that supplies a pull ID alone waits for an observation of that ID and number, which can arrive under a renamed repository. " +
			"The report_write_route query marks a launch for durable report submission. Use reports-worker-key to require a task's session and worker key. A marked task confirmation returns reports. " +
			"A projected step run sends session, its positive start ordinal and binding_id. Launch numbers increase within a run. " +
			"A task confirmation can save the text of the task for the launch's worker, in task_text with the plan and the review inputs that it was written from. " +
			"Dispatch saves it only while the launch still has these inputs, and a saved text never changes: a later confirmation answers the saved text, also when it brings another one. " +
			"The task_text of each answer to a task confirmation is empty while the launch has no text. " +
			"A downgrade seal consumes its exact launch number. A task can confirm the next number once every preceding number is accounted for.",
		Handler: (&Server{Server: s}).putRunLaunch, Resource: "launches", Kind: routing.KindItem, Key: "{run}/{number}",
		Query: runLaunchBindingQuery{},
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: report.Binding{}}, BodyLimit: taskTextBodyLimit, Shape: core.RouteShape{Status: http.StatusOK, Response: report.Confirmation{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue, NoRequestKey: true, NoCommand: "program-only:run-launch",
		Refusals: core.StoredVersionRefusals(core.SelectedPlanRefusals([]apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, core.IssueClosedRefusal,
			legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal, core.RunReportNoSessionRefusal, legionkit.RunReportMissingRefusal, legionkit.RunReportConflictRefusal,
			core.ProjectNotCoveredRefusal,
			{Condition: apicode.RunReportPullUnproved, Code: apicode.RunReportPullIdentityUnavailable}}...)...),
	}
})
