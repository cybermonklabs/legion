package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:     http.MethodGet,
	Pattern:    "/api/v1/search/coverage",
	Caller:     core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:      core.SightFilteredForAPI,
	OwnerRules: []store.OwnerRule{embedqueue.OwnerReadsSearchCoverage},
	Description: core.RouteDescriptionNumbers.Sprintf("Meaning search's coverage {identity, place, model, total, kinds, not_indexed}: the configured embedder's identity, its place (bedrock, azure, or dev for a local harness) and model, all three null with none configured; then, in total and for each kind (issue, document_block, comment_block, message_block, ask_part), the searchable items, how many carry a current vector from that identity, how many lack one, how many failed for good, and how many seconds the oldest lacking item has waited (null when none lacks). not_indexed names every kind of node neither leg of search holds a row of - component, session, document_version, result and handoff - each {kind, items}, items being how many of it the database holds, counted from the table that holds it; such a kind is named rather than left out, so a reader never reads it as a covered kind with nothing lacking, and it is in no total. Every number reads one database snapshot, under a 10 s statement_timeout. A statement that runs past it does not finish, so its counts are unknown, and answers 503 SEARCH_COVERAGE_TIMEOUT, which is no count of zero. The route answers 503 SEARCH_COVERAGE_NOT_FILLED until the selected counts are ready. More than %[1]d relevant unapplied marks or unfolded deltas returns 503 SEARCH_COVERAGE_FOLD_BEHIND. Each refusal is to be asked again later."+
		" The report counts every project and answers only an open caller who may read every project: an open member, or the deployment's shared token, and never a restricted member; "+
		"any other caller receives 404 NOT_FOUND and no counts."+
		" total and kinds report items, current, failed, lacking, and oldest_lacking_seconds. The covered "+
		"kinds are issue, document_block, comment_block, message_block, and ask_part. items counts searchable "+
		"entries and excludes text with nothing to embed. current counts entries embedded at their current "+
		"text by the configured identity. failed counts dead entries that are not current. lacking counts the "+
		"rest. oldest_lacking_seconds is the age of the oldest lacking entry, or null if none lacks a vector. "+
		"For a window kind, the block index defines which windows exist. The report counts queued text, "+
		"or its stored row when no text is queued. With no configured embedder, nothing counts as current. "+
		"The item counts derive from components, artifact_versions, check_results, and handoffs. The session "+
		"count comes from route_roster, which stores the listener's session list and counts zero before its "+
		"first answer. All counts read the same snapshot. A not_indexed entry has no current, lacking, or "+
		"failed fields, and its count is not included in total. With the fleet gate on, the read combines "+
		"applied coverage counts with committed marks the upkeep worker has not applied. With the gate off "+
		"and the kept triggers installed, it instead reads the kept base counts and unfolded deltas. Oldest "+
		"lacking ages use index probes. The read inspects at most one row beyond its %[1]d-row backlog bound, "+
		"not the corpus. SEARCH_COVERAGE_NOT_FILLED means the new counts have not activated and "+
		"no kept schema is available. SEARCH_COVERAGE_FOLD_BEHIND returns no counts until the relevant unapplied marks or unfolded deltas are within the bound.",
		embedqueue.CoverageDeltaBound()),
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).searchCoverage(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/search-coverage"),
	Read:      core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: model.SearchCoverage{}},
})
