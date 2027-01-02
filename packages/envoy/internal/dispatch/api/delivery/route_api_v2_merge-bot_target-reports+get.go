package delivery

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/merge-bot/target-reports", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		OwnerRules: []store.OwnerRule{store.OwnerJudgesPullRequestSights},
		Sight:      routing.SightOpenOnly, Resource: "target-reports", Kind: routing.KindReport, Read: core.ReadNoHistory,
		Description: "Reads the complete target report batches of accepted build-service runs at a staging commit. Each batch identifies its staging push and includes the test results, selection and member heads. A commit with no complete accepted batch returns an empty list. Where a batch holds a pull request that an issue of a project the viewer cannot see holds or links, or whose title, branch or rank names one, its targets, test case names, failures and selected targets are empty; its run, commit, results and members stay.",
		Handler:     (&Server{Server: s}).getMergeBotTargetReports,
		Query:       mergeBotTargetReportsQuery{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: mergeBotTargetReportsV2{}, Also: []routing.StatusBody{{Status: http.StatusNotFound}}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.RepositoryPathInvalidRefusal,
			{Condition: apicode.MergeBotCommitInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.MergeBotUnconfigured, Code: apicode.FeatureOff},
		},
	}
})
