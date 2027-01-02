package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchops/runs"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/runs/{run}/launches/{number}", Caller: routing.Caller{Kind: routing.CallerReportDaemon}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, FullMembersOnly: true, OutsideTeam: routing.OutsideTeamOfRun,
		Description: runs.BindLaunchDescription,
		Handler:     (&Server{Server: s}).putRunLaunch, Resource: "launches", Kind: routing.KindItem, Key: "{run}/{number}",
		Query: runLaunchBindingQuery{},
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: report.Binding{}}, BodyLimit: runs.BindLaunchBodyLimit, Shape: core.RouteShape{Status: http.StatusOK, Response: report.Confirmation{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue, NoRequestKey: true, NoCommand: "program-only:run-launch",
		Refusals: runs.BindLaunchRefusals(),
	}
})
