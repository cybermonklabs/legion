package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/merge-bot/target-reports", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.MergeBotCheck}},
		Sight:    routing.SightOpenOnly, Resource: "target-reports", Kind: routing.KindReport, Read: core.ReadNoHistory,
		Description: "Read the complete target report batches of accepted build-service runs at a staging commit. Each batch identifies its staging push and includes the test results, selection and member heads. " +
			"The answer holds every batch of the commit in one page: items, their total, and next, which is null. A commit with no complete accepted batch answers no item. " +
			"Where a batch holds a pull request that an issue of a project the viewer cannot see holds or links, or whose title, branch or rank names one, its targets, test case names, failures and selected targets are empty; its run, commit, results and members stay.",
		Handler:     (&apidelivery.Server{Server: s}).GetMergeBotTargetReports,
		Query:       apidelivery.MergeBotTargetReportsQuery{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: apidelivery.MergeBotTargetReportsPage{}, Also: []routing.StatusBody{{Status: http.StatusNotFound}}},
		RefusalForm: core.RefusalProblem,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.RepositoryPathInvalidRefusal,
			{Condition: apicode.MergeBotCommitInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.MergeBotUnconfigured, Code: apicode.FeatureOff},
		},
	}
})
