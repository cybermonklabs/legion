package legion

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/workflow/prepared-pull-check", Caller: routing.Caller{Kind: routing.CallerReportDaemon}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, FullMembersOnly: true, Scope: routing.ScopeNoWrite, ProjectOf: routing.ProjectPathIssue, NoRequestKey: true,
		OwnerRules: []store.OwnerRule{store.OwnerStoresPullRequestHeads},
		Description: "Check whether the unique current same-repository open pull on the legacy task's branch contains every supplied saved input. " +
			"Only the issue's own proved daemon may call this read. The daemon supplies the complete saved input map and checks the saved attempt before using the answer. " +
			"If supplied, number and head must match the observed pull. Only reason prepared includes the pull and permits a prepared start.",
		Handler: (&Server{Server: s}).checkPreparedPull, Resource: "prepared-pull-check", Kind: routing.KindComputation,
		Body:      routing.RequestBody{Kind: routing.BodyJSON, Type: preparedPullCheckInput{}},
		Shape:     core.RouteShape{Status: http.StatusOK, Response: preparedPullCheckResult{}},
		NoCommand: "program-only:task-workflow",
		Refusals:  []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal, core.RunReportNoSessionRefusal},
	}
})
