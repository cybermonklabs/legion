package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/search/results",
	Caller:      callerRule{Kind: callerSignedIn},
	Description: searchDescription(searchDeclaresTen),
	Handler:     (*server).search,
	Successor:   successorIs(http.MethodGet, "/search-results"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: asOfSearchAtACut, WriteNote: searchRecordWriteNote},
	Shape: routeShape{
		Status: http.StatusOK, Response: model.SearchResponse{}, Params: searchResultsRouteQuery{},
	},
})
