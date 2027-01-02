package search

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/search-coverage", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Internal:   core.InternalAddress{Programs: []core.Program{core.SearchMeasure, core.CoverageProbe}},
		Sight:      routing.SightFiltered,
		OwnerRules: []store.OwnerRule{store.OwnerReadsSearchCoverage},
		Read:       core.ReadNoHistory,
		Description: "Meaning search's coverage: the configured " +
			"embedder's identity, its place (bedrock, azure, or dev for a local harness) and model, all three null " +
			"with none configured; then, in total and for each kind (issue, document_block, comment_block, " +
			"message_block, ask_part), the searchable items, how many carry a current vector from that identity, how " +
			"many lack one, how many failed for good, and how many seconds the oldest lacking item has waited (null " +
			"when none lacks). not_indexed names every kind of node neither leg of search holds a row of - component, " +
			"session, document_version, result and handoff - items being how many of it the " +
			"database holds. Every number reads one database snapshot under a 10 s statement_timeout. " +
			"Once the search upkeep is active, the report combines applied counts with committed marks the " +
			"upkeep worker has not applied. Before the database first switches to it, the report combines the " +
			"base counts the older count triggers keep with the deltas not yet folded into them. " +
			"A statement that exceeds the timeout does not finish, so its counts are unknown, " +
			"and returns 503 SEARCH_COVERAGE_TIMEOUT, which is no count of zero. The route returns 503 " +
			"SEARCH_COVERAGE_NOT_FILLED only while the search upkeep is not active and the older count triggers " +
			"no longer work. More than 100,000 relevant unapplied marks or unfolded deltas returns 503 " +
			"SEARCH_COVERAGE_FOLD_BEHIND. Each refusal is to be asked again later. " +
			"The report counts the items of every project, so it is answered only to a caller that may read every " +
			"project and is no limited member; any other caller, a limited member who sees every project too, is " +
			"answered 404 NOT_FOUND, as a read nobody holds, and counts nothing.",
		Handler:  (&Server{Server: s}).searchCoverage,
		Resource: "search-coverage", Kind: routing.KindReport,
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: model.SearchCoverage{},
			NoETag: "Its oldest_lacking_seconds, in total and in each kind, is the seconds from the oldest item that " +
				"lacks a vector to the read's now(), so it moves each second while any item waits.",
		},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, searchCoverageTimedOutRefusal,
			searchCoverageNotFilledRefusal, searchCoverageFoldBehindRefusal,
			{Condition: apicode.SearchCoverageOutOfReach, Code: apicode.NotFound}},
	}
})
