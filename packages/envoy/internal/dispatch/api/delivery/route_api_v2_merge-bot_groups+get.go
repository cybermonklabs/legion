package delivery

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/merge-bot/groups", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		OwnerRules: []store.OwnerRule{store.OwnerJudgesPullRequestSights},
		Sight:      routing.SightOpenOnly,
		Resource:   "groups", Kind: routing.KindReport, Read: core.ReadNoHistory,
		Description: "The groups the merge bot chose for repo (owner/name, read in lower case) on day (YYYY-MM-DD, UTC), oldest first. " +
			"Each group gives its id, pass time, base, ordered members and delivery ranks. " +
			"Its fixed maximum size N comes from DISPATCH_MERGE_BOT_GROUP_SIZES at that pass. " +
			"Each group also gives its mode, its judgement (the order Dispatch judged the day's groups in) and each omitted pull request's judged head, delivery rank and reason code. " +
			"A reason can name the check, lower pull request or unread fact. A day with no group returns an empty list. " +
			"A pull request that an issue of a project the caller cannot see holds or links, or that names one in its title, branch or rank, keeps its number, head and reason: its rank says only whether it has an issue, and its check is empty. " +
			"A repo that is not owner/name returns 400 INVALID_REPOSITORY. A day that is not a date returns 400 INVALID_QUERY. " +
			"A UTC day wholly before the retention cutoff returns 410 MERGE_BOT_DAY_NOT_KEPT. " +
			"A Dispatch with no merge bot records returns 404 FEATURE_OFF. " +
			"This route reads stored groups and makes no GitHub request.",
		Handler:  (&Server{Server: s}).getMergeBotGroups,
		Query:    mergeBotDayQuery{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: mergeBotGroupsV2{}, Also: []routing.StatusBody{{Status: http.StatusNotFound}, {Status: http.StatusGone}}},
		Refusals: mergeBotGroupDayRefusals,
	}
})
