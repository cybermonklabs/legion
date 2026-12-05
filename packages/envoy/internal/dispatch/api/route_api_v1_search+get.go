package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/search",
	Caller:      callerRule{Kind: callerSignedIn},
	OwnerRules:  []store.OwnerRule{store.OwnerAsOfShadows, store.OwnerLookupAskAnsweredEvents, store.OwnerLookupAskMatches, store.OwnerLookupAskStateAfter, store.OwnerLookupAskStateAt, store.OwnerLookupCommentMatches, store.OwnerLookupDocumentMatches, store.OwnerLookupIssueMatches, store.OwnerLookupIssueMessageMatches, store.OwnerLookupTextVersionMatches},
	Description: searchDescription(searchDeclaresFour),
	Handler:     (*server).search,
	Successor:   deletedFor(http.MethodGet, "/search-results"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: asOfSearchAtACut, WriteNote: searchRecordWriteNote},
	Shape:       routeShape{Status: http.StatusOK, Response: model.SearchResponse{}, Params: searchRouteQuery{}},
})
