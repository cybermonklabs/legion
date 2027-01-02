package legion

import (
	"net/http"

	legionops "github.com/sjawhar/envoy/dispatchops/legion"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type taskTakeQuery struct {
	Return bool `query:"return"`
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/tasks/{task}/take", Caller: routing.Caller{Kind: routing.CallerReportDaemon}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, FullMembersOnly: true, OutsideTeam: routing.OutsideTeamOfTake, Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Description: legionops.Take.Huma.Description,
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
