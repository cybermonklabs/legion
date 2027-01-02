package delivery

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// GET /api/internal/merge-bot/state reads, for merge-bot-check alone, what the merge bot held at the
// start of a report window.
var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/merge-bot/state", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyInternal,
		Internal:   core.InternalAddress{Programs: []core.Program{core.MergeBotCheck}},
		OwnerRules: []store.OwnerRule{store.OwnerJudgesPullRequestSights},
		Sight:      routing.SightOpenOnly,
		Resource:   "state", Kind: routing.KindReport, Read: core.ReadNoHistory,
		Description: "What the merge bot held in repo (owner/name) at at, an RFC 3339 time. Both keys are required. " +
			"first_group_at is the pass time of the repository's first group, kept after the retention prunes that group. " +
			"group_at is the last proposal at or before at, and active_stagings the stagings in progress at at. " +
			"Ranks have the same visibility as group reads. " +
			"A repo that is not owner/name returns 400 INVALID_REPOSITORY. An at that is not an RFC 3339 time returns 400 INVALID_QUERY. " +
			"An at before the group retention cutoff returns 410 MERGE_BOT_DAY_NOT_KEPT. " +
			"A Dispatch with no merge bot records returns 404 FEATURE_OFF.",
		Handler: MergeBotState(s), Query: MergeBotStateQuery{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: MergeBotStateV2{}, Also: []routing.StatusBody{{Status: http.StatusNotFound}, {Status: http.StatusGone}}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.RepositoryPathInvalidRefusal,
			{Condition: apicode.MergeBotUnconfigured, Code: apicode.FeatureOff},
			{Condition: apicode.MergeBotStateQueryInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.MergeBotStateBeforeRetention, Code: apicode.MergeBotDayNotKept},
		},
	}
})
