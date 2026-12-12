package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/search/coverage",
	Auth:    authAny,
	Description: routeDescriptionNumbers.Sprintf("Meaning search's coverage {identity, place, model, total, kinds, not_indexed, next, last_move}: the configured current embedder's identity, its place (bedrock, azure, or dev for a local harness) and model, all three null with none configured; then, in total and for each kind (issue, document_block, comment_block, message_block, ask_part), the searchable items, how many carry a current vector in the current embedder's vector set, how many lack one, how many failed for good, and how many seconds the oldest lacking item has waited (null when none lacks). not_indexed names every kind of node neither leg of search holds a row of - component, session, document_version, result and handoff - each {kind, items}, items being how many of it the database holds, counted from the table that holds it; such a kind is named rather than left out, so a reader never reads it as a covered kind with nothing lacking, and it is in no total. Every number comes from counts the writes keep, read in one snapshot with each statement under a 10 s statement_timeout. A statement that runs past it does not finish, so its counts are unknown, and answers 503 SEARCH_COVERAGE_TIMEOUT, which is no count of zero; until the server's first fill of the counts since they were made has ended, or while the current embedder's vector set is a new set that is not filled yet, the route answers 503 SEARCH_COVERAGE_NOT_FILLED; and with more than %[1]d rows of writes not yet folded into the counts it answers 503 SEARCH_COVERAGE_FOLD_BEHIND. Each is to be asked again later."+
		" The report counts every project and answers only a caller that may read every project; "+
		"any other caller receives 404 NOT_FOUND and no counts."+
		" These fields count the current embedder's vector set alone. next is present only while a next "+
		"embedder is configured beside the current one: {identity, place, model, text_version, size, filled, "+
		"total, kinds}, the next embedder's vector set counted alone, the text version its texts are embedded "+
		"at (1 or 2), the size of its vectors, and whether it is filled: its fill is recorded (every owner "+
		"has its windows in it, it holds every issue, and its counts are folded) and every index of it stands. "+
		"The record of the fill is made once and never taken back; filled is false again while an index of "+
		"the set is gone, until it is built. last_move is present once search has moved from one vector set "+
		"to the next: {moved_at, from, to, to_lacking, to_failed, from_failed}, the moment of the newest move, "+
		"each set's {identity, text_version}, and at that moment the next set's lacking and failed items "+
		"and the current set's failed items."+
		" total and kinds report items, current, failed, lacking, and oldest_lacking_seconds. The covered "+
		"kinds are issue, document_block, comment_block, message_block, and ask_part. items counts searchable "+
		"entries and excludes text with nothing to embed. current counts entries embedded at their current "+
		"text in the current embedder's vector set. failed counts dead entries that are not current. lacking counts the "+
		"rest. oldest_lacking_seconds is the age of the oldest lacking entry, or null if none lacks a vector. "+
		"For a window kind, the indexer defines which windows exist and the report counts those rows. With no "+
		"configured embedder, nothing counts as current. The report reads kept counts derived from "+
		"components, artifact_versions, check_results, and handoffs. It reads the session count from "+
		"route_roster, which stores the listener's session list. Before a listener answer, the session count "+
		"is zero. All statements read the same transaction snapshot. A not_indexed entry has no current, "+
		"lacking, or failed fields. Its count is not included in total. The statement sums the base counts "+
		"and delta rows that the last fold did not include. It reads the oldest lacking age using the first "+
		"index entry for each probe. The amount read does not grow with the corpus. Before the background "+
		"count loop completes its first fill, or while the current embedder's new vector set is not filled, "+
		"the route returns 503 SEARCH_COVERAGE_NOT_FILLED: the search coverage counts are not filled yet; "+
		"try again later. More than %[1]d unfolded delta rows returns "+
		"503 SEARCH_COVERAGE_FOLD_BEHIND: more than %[1]d rows of writes are not folded into the search "+
		"coverage counts yet; try again later. The report does not return counts in this case.",
		embedqueue.CoverageDeltaBound()),
	Handler:   (*server).searchCoverage,
	Successor: successorIs(http.MethodGet, "/search-coverage"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:     routeShape{Status: http.StatusOK, Response: model.SearchCoverage{}},
})
