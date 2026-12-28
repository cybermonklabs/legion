package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method:     http.MethodGet,
		Pattern:    "/merge-bot/groups",
		Caller:     callerRule{Kind: callerSignedIn},
		Versions:   onlyV2,
		OwnerRules: []store.OwnerRule{store.OwnerReadsRepositoryReferences},
		Sight:      sightOpenOnly,
		Resource:   "groups", Kind: kindReport, Read: readNoHistory,
		Description: "The groups the merge bot chose for repo (owner/name, read in lower case) on day (YYYY-MM-DD, UTC), oldest first. " +
			"Each group gives its id, pass time, base, ordered members and delivery ranks. " +
			"Its fixed maximum size N comes from DISPATCH_MERGE_BOT_GROUP_SIZES at that pass. " +
			"Each group also gives its mode, its judgement (the order Dispatch judged the day's groups in) and each omitted pull request's judged head, delivery rank and reason code. " +
			"A reason can name the check, lower pull request or unread fact. A day with no group returns an empty list. " +
			"Members and omissions whose pull request the caller cannot read are absent; the configured maximum size is unchanged. " +
			"A repo that is not owner/name returns 400 INVALID_REPOSITORY. A day that is not a date returns 400 INVALID_QUERY. " +
			"A Dispatch with no merge bot records returns 404 FEATURE_OFF. " +
			"This route reads stored groups and makes no GitHub request.",
		Handler:  s.getMergeBotGroups,
		Query:    mergeBotDayQuery{},
		Shape:    routeShape{Status: http.StatusOK, Response: mergeBotGroupsV2{}, Also: []routeAnswer{{Status: http.StatusNotFound}}},
		Refusals: mergeBotDayRefusals,
	}
})
