package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/search/coverage",
	Auth:        authAny,
	Description: "Meaning search's coverage {identity, place, model, total, kinds, not_indexed, next, last_move}: the configured current embedder's identity, its place (bedrock, azure, or dev for a local harness) and model, all three null with none configured; then, in total and for each kind (issue, document_block, comment_block, message_block, ask_part), the searchable items, how many carry a current vector in the current embedder's vector set, how many lack one, how many failed for good, and how many seconds the oldest lacking item has waited (null when none lacks). not_indexed names every kind of node neither leg of search holds a row of - component, session, document_version, result and handoff - each {kind, items}, items being how many of it the database holds, counted from the table that holds it; such a kind is named rather than left out, so a reader never reads it as a covered kind with nothing lacking, and it is in no total. These fields count the current embedder's vector set alone. next is present only while a next embedder is configured beside the current one: {identity, place, model, text_version, size, filled, total, kinds}, the next embedder's vector set counted alone, the text version its texts are embedded at (1 or 2), the size of its vectors, and whether it is filled: its fill is recorded (every owner has its windows in it, it holds every issue, and its counts are folded) and every index of it stands. The record of the fill is made once and never taken back; filled is false again while an index of the set is gone, until it is built. last_move is present once search has moved from one vector set to the next: {moved_at, from, to, to_lacking, to_failed, from_failed}, the moment of the newest move, each set's {identity, text_version}, and at that moment the next set's lacking and failed items and the current set's failed items. Every number comes from counts the writes keep, read in one snapshot under a 10 s statement_timeout. A statement that runs past it counts nothing and answers 503 SEARCH_COVERAGE_TIMEOUT; until the server's first fill of the counts since they were made has ended, and while the current embedder's vector set is a new set that is not filled yet, the route answers 503 SEARCH_COVERAGE_NOT_FILLED; and with more than 100,000 rows of writes not yet folded into the counts it answers 503 SEARCH_COVERAGE_FOLD_BEHIND. Each is to be asked again later.",
	Handler:     (*server).searchCoverage,
	Successor:   successorIs(http.MethodGet, "/search-coverage"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: model.SearchCoverage{}},
})
