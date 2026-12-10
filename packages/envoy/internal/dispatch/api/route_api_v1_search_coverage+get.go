package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/search/coverage",
	Auth:        authAny,
	Description: "Meaning search's coverage {identity, place, model, total, kinds, not_indexed}: the configured embedder's identity, its place (bedrock, azure, or dev for a local harness) and model, all three null with none configured; then, in total and for each kind (issue, document_block, comment_block, message_block, ask_part), the searchable items, how many carry a current vector from that identity, how many lack one, how many failed for good, and how many seconds the oldest lacking item has waited (null when none lacks). not_indexed names every kind of node neither leg of search holds a row of - component, session, document_version, result and handoff - each {kind, items}, items being how many of it the database holds, counted from the table that holds it; such a kind is named rather than left out, so a reader never reads it as a covered kind with nothing lacking, and it is in no total. Every number comes from counts the writes keep, read in one statement under a 10 s statement_timeout. A statement that runs past it counts nothing and answers 503 SEARCH_COVERAGE_TIMEOUT; until the server's first fill of the counts since they were made has ended, the route answers 503 SEARCH_COVERAGE_NOT_FILLED; and with more than 100,000 rows of writes not yet folded into the counts it answers 503 SEARCH_COVERAGE_FOLD_BEHIND. Each is to be asked again later. The report counts the items of every project, so it is answered only to a caller that may read every project; any other caller is answered 404 NOT_FOUND, as a read nobody holds, and counts nothing.",
	Handler:     (*server).searchCoverage,
	Successor:   successorIs(http.MethodGet, "/search-coverage"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: model.SearchCoverage{}},
})
