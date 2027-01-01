package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
)

// GET /api/internal/merges reads one kind of the merge bot's records for merge-bot-check. Each kind is a
// case of delivery.Merges, and its words, answer and refusals join this row.
var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/merges", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.MergeBotCheck}},
		Sight:    core.SightOpenOnlyForAPI, Resource: "merges", Kind: core.KindReportForAPI, Read: core.ReadNoHistory,
		Description: "Read one kind of the merge bot's records in repo (owner/name). kind names the kind. " +
			"kind=first_readiness reads the merge bot's record of first readiness. " +
			"Numbers is an optional comma-separated list of up to 100 pull request numbers. Each retained record gives the first ready and first unread times and their source proposals, and the earliest delivery rank if it was read. " +
			"Ranks have the same visibility as group reads. A pull request whose first readiness expired has history_incomplete set. " +
			"At is an optional RFC 3339 report start. It includes the proposal at that time and stagings already in progress. A start before the group retention cutoff returns 410 MERGE_BOT_DAY_NOT_KEPT.",
		Handler: delivery.Merges(s), Query: delivery.MergesQuery{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: delivery.MergeBotFirstReadinessReportV2{}, Also: []core.RouteAnswer{{Status: http.StatusNotFound}, {Status: http.StatusGone}}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.RepositoryPathInvalidRefusal,
			{Condition: apicode.MergeBotUnconfigured, Code: apicode.FeatureOff},
			{Condition: apicode.MergeBotReadinessQueryInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.MergeBotReadinessBeforeRetention, Code: apicode.MergeBotDayNotKept},
		},
	}
})
