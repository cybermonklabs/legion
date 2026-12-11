package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/search-coverage", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/search/coverage"),
		Description: "Meaning search's coverage: the configured current " +
			"embedder's identity, its place (bedrock, azure, or dev for a local harness) and model, all three null " +
			"with none configured; then, in total and for each kind (issue, document_block, comment_block, " +
			"message_block, ask_part), the searchable items, how many carry a current vector in the current " +
			"embedder's vector set, how many lack one, how many failed for good, and how many seconds the oldest " +
			"lacking item has waited (null when none lacks). not_indexed names every kind of node neither leg of " +
			"search holds a row of - component, session, document_version, result and handoff - items being how " +
			"many of it the database holds. These fields count the current embedder's vector set alone. next is " +
			"present only while a next embedder is configured beside the current one: the next embedder's vector " +
			"set counted alone, with its identity, place and model, the text version its texts are embedded at (1 " +
			"or 2), the size of its vectors, whether it is filled - its fill is recorded (every owner has its " +
			"windows in it, it holds every issue, and its counts are folded) and every index of it stands; the " +
			"record of the fill is made once and never taken back, and filled is false again while an index of " +
			"the set is gone, until it is built - and its " +
			"total and kinds. last_move is present once search has moved from one vector set to the next: the " +
			"moment of the newest move (moved_at), each set's identity and text version (from, to), and at that " +
			"moment the next set's lacking and failed items (to_lacking, to_failed) and the current set's failed " +
			"items (from_failed). Every number comes from counts the writes keep, read in one transaction " +
			"snapshot, with each statement under a 10 s statement_timeout. A statement that runs past it does " +
			"not finish, so its counts are unknown, and answers 503 SEARCH_COVERAGE_TIMEOUT, which is no count of " +
			"zero; until the server's first fill of the counts has ended, or while the current embedder's new " +
			"vector set is not filled, the route answers 503 SEARCH_COVERAGE_NOT_FILLED; and with more than " +
			"100,000 rows of writes not yet folded into the counts it answers 503 SEARCH_COVERAGE_FOLD_BEHIND. " +
			"Each is to be asked again later. " +
			"The report counts the items of every project, so it is answered only to a caller that may read every " +
			"project; any other caller is answered 404 NOT_FOUND, as a read nobody holds, and counts nothing.",
		Handler:  s.searchCoverage,
		Resource: "search-coverage", Kind: kindReport,
		Shape: routeShape{
			Status: http.StatusOK, Response: model.SearchCoverage{},
			NoETag: "Its oldest_lacking_seconds, in total and in each kind, is the seconds from the oldest item that " +
				"lacks a vector to the read's now() (embedqueue's coverageReadStatement), so it moves each second " +
				"while any item waits.",
		},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, searchCoverageTimedOutRefusal,
			searchCoverageNotFilledRefusal, searchCoverageFoldBehindRefusal,
			{Condition: apicode.SearchCoverageOutOfReach, Code: apicode.NotFound}},
	}
})
