package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/merge-bot/target-reports", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI, Resource: "target-reports", Kind: core.KindReportForAPI, Read: core.ReadNoHistory,
		Description: "Reads the complete target report batches of accepted build-service runs at a staging commit. Each batch identifies its staging push and includes the test results, selection and member heads. A commit with no complete accepted batch returns an empty list.",
		Handler:     (&server{Server: s}).getMergeBotTargetReports,
		Query:       mergeBotTargetReportsQuery{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: mergeBotTargetReportsV2{}, Also: []core.RouteAnswer{{Status: http.StatusNotFound}}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.RepositoryPathInvalidRefusal,
			{Condition: apicode.MergeBotCommitInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.MergeBotUnconfigured, Code: apicode.FeatureOff},
		},
	}
})
