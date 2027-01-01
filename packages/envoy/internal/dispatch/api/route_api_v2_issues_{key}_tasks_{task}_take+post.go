package api

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type taskTakeQuery struct {
	Return bool `query:"return"`
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/tasks/{task}/take", Caller: core.CallerRule{Kind: core.CallerReportDaemonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI, OutsideTeam: core.OutsideTeamOfTake, Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI,
		Description: "Take a task at its saved readiness revision. Use @plan for the issue's plan task. The proven executing daemon supplies the durable request ID. For another issue's work it names its active team issue and confirms capability for the source repository and role. Repeating a custody take recovers its grant while current. Send return=true and retry together to return held work using its recorded failure evidence. Earlier receivers refuse the query before taking work. Repeating a return request recovers its recorded grant or refusal.",
		Handler:     (&server{Server: s}).takeTask, Resource: "take", Kind: core.KindSingletonForAPI, Key: "{task}",
		Query:        taskTakeQuery{},
		Body:         core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: report.TaskTake{}},
		Shape:        core.RouteShape{Status: http.StatusOK, Response: report.TaskGrant{}},
		NoRequestKey: true, NoCommand: "program-only:task-workflow",
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.IssueMissingRefusal, runReportInputRefusal, runReportForbiddenRefusal,
			runReportMissingRefusal, runReportConflictRefusal, taskNeedsFleetBehindRefusal},
	}
})
