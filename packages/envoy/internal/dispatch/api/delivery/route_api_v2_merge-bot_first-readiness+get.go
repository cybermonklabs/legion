package delivery

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/merge-bot/first-readiness", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI, Resource: "first-readiness", Kind: core.KindReportForAPI, Read: core.ReadNoHistory,
		Description: "The merge bot's record of first readiness in repo (owner/name). " +
			"Numbers is an optional comma-separated list of up to 100 pull request numbers. Each retained record gives the first ready and first unread times and their source proposals, and the earliest delivery rank if it was read. " +
			"Ranks have the same visibility as group reads. A pull request whose first readiness expired has history_incomplete set. " +
			"At is an optional RFC 3339 report start. It includes the proposal at that time and stagings already in progress. A start before the group retention cutoff returns 410 MERGE_BOT_DAY_NOT_KEPT.",
		Handler: (&Server{Server: s}).getMergeBotFirstReadiness, Query: mergeBotFirstReadinessQuery{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: mergeBotFirstReadinessReportV2{}, Also: []core.RouteAnswer{{Status: http.StatusNotFound}, {Status: http.StatusGone}}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.RepositoryPathInvalidRefusal,
			{Condition: apicode.MergeBotUnconfigured, Code: apicode.FeatureOff},
			{Condition: apicode.MergeBotReadinessQueryInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.MergeBotReadinessBeforeRetention, Code: apicode.MergeBotDayNotKept},
		},
		RefusalForm: core.RefusalProblem,
	}
})
