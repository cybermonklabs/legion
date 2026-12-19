package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/search-coverage", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/search/coverage"),
		Description: routeDescriptionNumbers.Sprintf("Meaning search's coverage: the configured embedder's identity, "+
			"place (bedrock, azure or dev for a local harness) and model, all null when none is configured. "+
			"total and each covered kind report items, current, failed, lacking and oldest_lacking_seconds. "+
			"The covered kinds are issue, document_block, comment_block, message_block and ask_part. "+
			"items counts searchable entries, excluding text with nothing to embed. current counts entries "+
			"embedded at their current text by the configured identity. failed counts dead entries that are "+
			"not current. lacking counts the rest. oldest_lacking_seconds is the oldest lacking entry's age, "+
			"or null when none lacks a vector. For window kinds, the indexer defines which windows exist. "+
			"The report counts those rows. Without an embedder, no entry counts as current. "+
			"not_indexed names component, session, document_version, result and handoff, which neither search "+
			"leg indexes. Each entry has kind and items, with no current, lacking or failed. These counts are "+
			"excluded from total, not presented as covered kinds with nothing lacking. Counts derive from "+
			"components, artifact_versions, check_results and handoffs. Sessions come from route_roster, "+
			"the stored listener roster, and count zero before a listener answer. "+
			"One statement reads all counts from one snapshot under a 10-second statement_timeout. It sums "+
			"base counts and unfolded deltas. Each oldest-lacking probe reads its first index entry, so the "+
			"amount read does not grow with the corpus. A timeout gives 503 SEARCH_COVERAGE_TIMEOUT and no counts. "+
			"Before the first background fill completes, 503 SEARCH_COVERAGE_NOT_FILLED gives no counts. "+
			"More than %[1]d unfolded delta rows gives 503 SEARCH_COVERAGE_FOLD_BEHIND and no counts. "+
			"Ask again later after each of these refusals. "+
			"The report counts the items of every project, so it is answered only to a caller that may read every "+
			"project; any other caller is answered 404 NOT_FOUND, as a read nobody holds, and counts nothing.", embedqueue.CoverageDeltaBound()),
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
