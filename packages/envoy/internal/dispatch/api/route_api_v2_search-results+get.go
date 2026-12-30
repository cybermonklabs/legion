package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/search-results", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight:       sightFiltered,
		Read:        s.declaredRead("GET /api/v1/search/results"),
		Description: searchResultsV2Description,
		Handler:     s.searchResultsV2,
		Resource:    "search-results", Kind: kindCollection,
		TimeFields: []string{"written_at"}, CrossProject: true,
		Query: searchResultsV2Query{},
		Shape: routeShape{
			Status: http.StatusOK, Response: searchResultsV2{},
			NoETag: "Each read records a search of its own: its search_id is a new id for each read " +
				"(newSearchTrace, searchResultsV2), and its took_ms is the time that read's search took " +
				"(runKeywordSearch, runMeaningSearch).",
		},
		List: listBounds{Default: searchDefaultLimit, Max: searchMaxLimit},
		Refusals: listRefusals(queryProjectMalformedRefusal, numberProjectMalformedRefusal, issueStatusInvalidRefusal,
			searchAuthorInvalidRefusal, valuePastBoundRefusal, searchTimedOutRefusal, searchBusyRefusal,
			apicode.Refusal{Condition: apicode.SearchResultsQueryInvalid, Code: apicode.InvalidQuery}),
		RefusalForm: RefusalProblem,
	}
})
