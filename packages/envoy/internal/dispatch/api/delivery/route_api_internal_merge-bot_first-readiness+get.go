package delivery

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// GET /api/internal/merge-bot/first-readiness reads the merge bot's record of first readiness for
// merge-bot-check alone.
var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/merge-bot/first-readiness", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyInternal,
		Internal:   core.InternalAddress{Programs: []core.Program{core.MergeBotCheck}},
		OwnerRules: []store.OwnerRule{store.OwnerJudgesPullRequestSights},
		Sight:      routing.SightOpenOnly,
		Resource:   "first-readiness", Kind: routing.KindReport, Read: core.ReadNoHistory,
		Description: "The merge bot's record of first readiness in repo (owner/name) for numbers, a comma-separated list of 1 to 100 pull request numbers. Both keys are required. " +
			"Items holds one row for each of those pull requests with a record, in number order: the first ready and first unread times and their source proposals, and the earliest delivery rank if it was read. " +
			"Ranks have the same visibility as group reads. A pull request whose first readiness expired has history_incomplete set. " +
			"Total is the number of items. Next is always null: every requested row is in this one answer. " +
			"A repo that is not owner/name returns 400 INVALID_REPOSITORY. Numbers that do not give 1 to 100 positive numbers return 400 INVALID_QUERY. " +
			"A Dispatch with no merge bot records returns 404 FEATURE_OFF.",
		Handler: MergeBotFirstReadiness(s), Query: MergeBotFirstReadinessQuery{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: MergeBotFirstReadinessPageV2{}, Also: []routing.StatusBody{{Status: http.StatusNotFound}}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.RepositoryPathInvalidRefusal,
			{Condition: apicode.MergeBotUnconfigured, Code: apicode.FeatureOff},
			{Condition: apicode.MergeBotReadinessQueryInvalid, Code: apicode.InvalidQuery},
		},
	}
})
