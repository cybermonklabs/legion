package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/search-coverage", Auth: authAny, Versions: onlyV2,
		Sight: sightFiltered,
		Read:  declaredRead("GET /api/v1/search/coverage"),
		Description: "Meaning search's coverage: the configured " +
			"embedder's identity, its place (bedrock, azure, or dev for a local harness) and model, all three null " +
			"with none configured; then, in total and for each kind (issue, document_block, comment_block, " +
			"message_block, ask_part), the searchable items, how many carry a current vector from that identity, how " +
			"many lack one, how many failed for good, and how many seconds the oldest lacking item has waited (null " +
			"when none lacks). not_indexed names every kind of node neither leg of search holds a row of - component, " +
			"session, document_version, result and handoff - items being how many of it the " +
			"database holds. While no project is private, the caller is not a restricted member and no comment or " +
			"ask is reserved for its author, every number comes from counts the writes keep; in every other case " +
			"the report counts the rows that the caller may read, so a row hidden from the caller changes no count " +
			"and no age. One statement reads every number, so they all read " +
			"one snapshot, under a 10 s statement_timeout. A statement that runs past it does not finish, so its " +
			"counts are unknown, and answers 503 SEARCH_COVERAGE_TIMEOUT, which is no count of zero; until the " +
			"server's first fill of the counts since they were made has ended, the route answers 503 " +
			"SEARCH_COVERAGE_NOT_FILLED; and with more than 100,000 rows of writes not yet " +
			"folded into the kept counts, a report read from them answers 503 SEARCH_COVERAGE_FOLD_BEHIND. Each is " +
			"to be asked again later. " +
			"The report is answered only to a caller that may read every " +
			"project; any other caller is answered 404 NOT_FOUND, as a read nobody holds, and counts nothing.",
		Handler:  s.searchCoverage,
		Resource: "search-coverage", Kind: kindReport,
		Shape: routeShape{
			Status: http.StatusOK, Response: model.SearchCoverage{},
			NoETag: "Its oldest_lacking_seconds, in total and in each kind, is the seconds from the oldest item that " +
				"lacks a vector to the read's now() (embedqueue's Coverage), so it moves each second " +
				"while any item waits.",
		},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, searchCoverageTimedOutRefusal,
			searchCoverageNotFilledRefusal, searchCoverageFoldBehindRefusal,
			{Condition: apicode.SearchCoverageOutOfReach, Code: apicode.NotFound}},
	}
})
