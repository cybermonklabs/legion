package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/search",
	Auth:        authAny,
	Description: searchDescription(searchDeclaresFour),
	Handler:     (*server).search,
	Successor:   deletedFor(http.MethodGet, "/search-results"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: asOfSearchAtACut, WriteNote: searchRecordWriteNote},
	Shape:       routeShape{Status: http.StatusOK, Response: model.SearchResponse{}, Params: searchRouteQuery{}},
})
