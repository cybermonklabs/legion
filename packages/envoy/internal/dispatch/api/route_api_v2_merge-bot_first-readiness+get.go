package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/merge-bot/first-readiness", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightOpenOnly, Resource: "first-readiness", Kind: kindReport, Read: readNoHistory,
		Description: "The merge bot's record of first readiness in repo (owner/name). " +
			"Numbers is an optional comma-separated list of up to 100 pull request numbers. Each retained record gives the first ready and first unread times and their source proposals, and the earliest delivery rank if it was read. " +
			"Ranks have the same visibility as group reads. A pull request whose first readiness expired has history_incomplete set. " +
			"At is an optional RFC 3339 report start. It includes the proposal at that time and stagings already in progress. A start before the group retention cutoff returns 410 MERGE_BOT_DAY_NOT_KEPT.",
		Handler: s.getMergeBotFirstReadiness, Query: mergeBotFirstReadinessQuery{},
		Shape: routeShape{Status: http.StatusOK, Response: mergeBotFirstReadinessReportV2{}, Also: []routeAnswer{{Status: http.StatusNotFound}, {Status: http.StatusGone}}},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, repositoryPathInvalidRefusal,
			{Condition: apicode.MergeBotUnconfigured, Code: apicode.FeatureOff},
			{Condition: apicode.MergeBotReadinessQueryInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.MergeBotReadinessBeforeRetention, Code: apicode.MergeBotDayNotKept},
		},
	}
})
