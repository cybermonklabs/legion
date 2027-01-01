package legion

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/tasks/{task}/take", Caller: core.CallerRule{Kind: core.CallerReportDaemonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI, OutsideTeam: core.OutsideTeamOfTake, Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI,
		Description: "Take a task at its saved readiness revision. Use @plan for the issue's plan task. The proven executing daemon supplies the durable request ID. For another issue's work it names its active team issue and confirms capability for the source repository and role. An exact retry returns the current grant. A new take of a generated production task is refused RUN_REPORT_CONFLICT unless the Verification version that verified close reads lists an after_merge or default_branch check that names no ci_check.",
		Handler:     (&Server{Server: s}).takeTask, Resource: "take", Kind: core.KindSingletonForAPI, Key: "{task}",
		Body:         core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: report.TaskTake{}},
		Shape:        core.RouteShape{Status: http.StatusOK, Response: report.TaskGrant{}},
		NoRequestKey: true, NoCommand: "program-only:task-workflow",
		Refusals: core.StoredVersionRefusals(core.SelectedPlanRefusals([]apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal, core.RunReportNoSessionRefusal,
			legionkit.RunReportMissingRefusal, legionkit.RunReportConflictRefusal, taskNeedsFleetBehindRefusal,
			core.ProjectNotCoveredRefusal}...)...),
	}
})
