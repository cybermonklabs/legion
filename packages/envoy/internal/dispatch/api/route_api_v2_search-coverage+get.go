package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/search-coverage", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:      core.SightFilteredForAPI,
		OwnerRules: []store.OwnerRule{embedqueue.OwnerReadsSearchCoverage}[:0],
		Read:       s.DeclaredRead("GET /api/v1/search/coverage"),
		Description: "Meaning search's coverage: the configured " +
			"embedder's identity, its place (bedrock, azure, or dev for a local harness) and model, all three null " +
			"with none configured; then, in total and for each kind (issue, document_block, comment_block, " +
			"message_block, ask_part), the searchable items, how many carry a current vector from that identity, how " +
			"many lack one, how many failed for good, and how many seconds the oldest lacking item has waited (null " +
			"when none lacks). not_indexed names every kind of node neither leg of search holds a row of - component, " +
			"session, document_version, result and handoff - items being how many of it the " +
			"database holds. Every number reads one database snapshot under a 10 s statement_timeout. " +
			"With the fleet gate on, the report combines applied counts with committed marks the upkeep worker " +
			"has not applied. With the gate off and the kept triggers installed, it reads the kept base and " +
			"unfolded deltas. A statement that exceeds the timeout does not finish, so its counts are unknown, " +
			"and returns 503 SEARCH_COVERAGE_TIMEOUT, which is no count of zero. The route returns 503 " +
			"SEARCH_COVERAGE_NOT_FILLED while the new counts have not " +
			"activated and no kept schema is available. More than 100,000 relevant unapplied marks or unfolded " +
			"deltas returns 503 SEARCH_COVERAGE_FOLD_BEHIND. Each refusal is to be asked again later. " +
			"The report counts the items of every project, so it is answered only to an open caller that may read " +
			"every project: an open member, or the deployment's shared token, and never a restricted member; any " +
			"other caller is answered 404 NOT_FOUND, as a read nobody holds, and counts nothing.",
		Handler:  (&server{Server: s}).searchCoverage,
		Resource: "search-coverage", Kind: core.KindReportForAPI,
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: model.SearchCoverage{},
			NoETag: "Its oldest_lacking_seconds, in total and in each kind, is the seconds from the oldest item that " +
				"lacks a vector to the read's now() (embedqueue's coverageReadStatement), so it moves each second " +
				"while any item waits.",
		},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, searchCoverageTimedOutRefusal,
			searchCoverageNotFilledRefusal, searchCoverageFoldBehindRefusal,
			{Condition: apicode.SearchCoverageOutOfReach, Code: apicode.NotFound}},
	}
})
