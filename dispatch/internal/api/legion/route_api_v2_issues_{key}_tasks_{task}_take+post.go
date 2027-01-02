package legion

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/documentkit"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/legionkit"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

type taskTakeQuery struct {
	Return bool `query:"return"`
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/tasks/{task}/take", Caller: routing.Caller{Kind: routing.CallerReportDaemon}, Versions: routing.OnlyV2,
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionDaemon}},
		Sight:    routing.SightPath, FullMembersOnly: true, OutsideTeam: routing.OutsideTeamOfTake, Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Description: "Take a task at its saved readiness revision. Use @plan for the issue's plan task. The proven executing daemon supplies the durable request ID. For another issue's work it names its active team issue and confirms capability for the source repository and role. Repeating a custody take recovers its grant while current. Send return=true and retry together to return held work using its recorded failure evidence. Earlier receivers refuse the query before taking work. Repeating a return request recovers its recorded grant or refusal. Daemons sending Legion-Task-Return: grouped use explicit Returns. For other proven daemons, an ordinary take can also return settled failed work.",
		Handler:     (&Server{Server: s}).takeTask, Resource: "take", Kind: routing.KindSingleton, Key: "{task}",
		Query:        taskTakeQuery{},
		Body:         routing.RequestBody{Kind: routing.BodyJSON, Type: report.TaskTake{}},
		Shape:        core.RouteShape{Status: http.StatusOK, Response: report.TaskGrant{}},
		NoRequestKey: true, NoCommand: "program-only:task-workflow",
		Refusals: core.StoredVersionRefusals(core.SelectedPlanRefusals([]apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal, core.RunReportNoSessionRefusal,
			legionkit.RunReportMissingRefusal, legionkit.RunReportConflictRefusal, taskNeedsFleetBehindRefusal,
			core.ProjectNotCoveredRefusal}...)...),
	}
})
