package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	OwnerRules: []store.OwnerRule{store.OwnerReadsSearchCandidates},
	Method:     http.MethodGet,
	Pattern:    "/api/v1/search/results",
	Caller:     callerRule{Kind: callerSignedIn},
	Sight:      sightFiltered,
	Description: searchDescription(searchDeclaresTen) +
		" In v1 this route declares all ten search parameters. Clients send number_project, status, author, " +
		"updated_since, and keywords_only here. A build before those parameters returns 404 NOT_FOUND for " +
		"this path. On the older search path it may ignore the parameter and return unfiltered rows. The " +
		"server retrieves candidates only for the requested kinds, including at an as_of cut.",
	Handler:   (*server).search,
	Successor: successorIs(http.MethodGet, "/search-results"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: asOfSearchAtACut, WriteNote: searchRecordWriteNote},
	Shape: routeShape{
		Status: http.StatusOK, Response: displaymodel.SearchResponse{}, Params: searchResultsRouteQuery{},
	},
	AbsentFields: asof.SearchFields(),
})
