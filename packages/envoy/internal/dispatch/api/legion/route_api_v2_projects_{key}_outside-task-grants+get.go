package legion

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/outside-task-grants", Caller: core.CallerRule{Kind: core.CallerReportDaemonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI, Read: core.ReadNoHistory, Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathProjectForAPI,
		Description: "Read original tasks held by this project's teams outside their own issue. The project's proven daemon reads current grants, including grants whose release is still closing, for source projects its credential can read.",
		Handler:     (&Server{Server: s}).listOutsideTaskGrants, Resource: "outside-task-grants", Kind: core.KindCollectionForAPI,
		Shape:     core.RouteShape{Status: http.StatusOK, Response: outsideTaskGrants{}},
		NoCommand: "program-only:task-workflow",
		Refusals:  []apicode.Refusal{core.UndeclaredKeyRefusal, core.ProjectMissingRefusal, legionkit.RunReportForbiddenRefusal, core.RunReportNoSessionRefusal},
	}
})
