package legion

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
)

type taskTakeQuery struct {
	Return bool `query:"return"`
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/tasks/{task}/take", Caller: core.CallerRule{Kind: core.CallerReportDaemonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI, OutsideTeam: core.OutsideTeamOfTake, Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI,
		Description: "Take a task at its saved readiness revision. Use @plan for the issue's plan task. The proven executing daemon supplies the durable request ID. For another issue's work it names its active team issue and confirms capability for the source repository and role. Repeating a custody take recovers its grant while current. Send return=true and retry together to return held work using its recorded failure evidence. Earlier receivers refuse the query before taking work. Repeating a return request recovers its recorded grant or refusal. Daemons sending Legion-Task-Return: grouped use explicit Returns. For other proven daemons, an ordinary take can also return settled failed work.",
		Handler:     (&Server{Server: s}).takeTask, Resource: "take", Kind: core.KindSingletonForAPI, Key: "{task}",
		Query:        taskTakeQuery{},
		Body:         core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: report.TaskTake{}},
		Shape:        core.RouteShape{Status: http.StatusOK, Response: report.TaskGrant{}},
		NoRequestKey: true, NoCommand: "program-only:task-workflow",
		Refusals: core.StoredVersionRefusals(core.SelectedPlanRefusals([]apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal, core.RunReportNoSessionRefusal,
			legionkit.RunReportMissingRefusal, legionkit.RunReportConflictRefusal, taskNeedsFleetBehindRefusal,
			core.ProjectNotCoveredRefusal}...)...),
	}
})
