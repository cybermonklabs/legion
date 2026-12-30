package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/merge-bot/groups", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		OwnerRules: []store.OwnerRule{store.OwnerReadsRepositoryReferences, store.OwnerReadsMergeBatches},
		Sight:      core.SightOpenOnlyForAPI,
		Resource:   "groups", Kind: core.KindReportForAPI, Read: core.ReadNoHistory,
		Description: "The groups the merge bot chose for repo (owner/name, read in lower case) on day (YYYY-MM-DD, UTC), oldest first. " +
			"Each group gives its id, pass time, base, ordered members and delivery ranks. " +
			"Its fixed maximum size N comes from DISPATCH_MERGE_BOT_GROUP_SIZES at that pass. " +
			"Each group also gives its mode, its judgement (the order Dispatch judged the day's groups in) and each omitted pull request's judged head, delivery rank and reason code. " +
			"A reason can name the check, lower pull request or unread fact. A day with no group returns an empty list. " +
			"A group that lists a pull request the caller cannot read is absent, and nothing in the answer tells of it. " +
			"A caller who does not see every project is given the check and the fact of an omitted pull request only where a record says which pull requests they name; its reason code stays. " +
			"A repository hidden from the caller answers as an unknown repository, with an empty list. " +
			"A repo that is not owner/name returns 400 INVALID_REPOSITORY. A day that is not a date returns 400 INVALID_QUERY. " +
			"A Dispatch with no merge bot records returns 404 FEATURE_OFF. " +
			"This route reads stored groups and makes no GitHub request.",
		Handler:  (&server{Server: s}).getMergeBotGroups,
		Query:    mergeBotDayQuery{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: mergeBotGroupsV2{}, Also: []core.RouteAnswer{{Status: http.StatusNotFound}}},
		Refusals: mergeBotDayRefusals,
	}
})
