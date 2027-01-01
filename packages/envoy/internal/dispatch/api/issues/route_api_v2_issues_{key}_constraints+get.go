package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/constraints", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
		Description: "The constraints under the issue that the caller may see, in the order they were written: each with " +
			"its address dispatch://constraint/<uuid>, id, standard, reference, measurement, value and taken_where (null " +
			"where it holds none), author (the person or session that wrote it, null where the write named only a " +
			"workload), created_at, state and visibility. A constraint reserved for its author is in its author's list " +
			"alone, and total counts it for no other caller; a constraint that is gone is in no list. " +
			"Dispatch-Trees: 1 adds standard_tree, reference_tree, measurement_tree, value_tree and taken_where_tree " +
			"beside each of those texts the constraint holds. With no limit, reads the whole list; limit (1 or more) and " +
			"offset select a page. Answers {items, total, limit, offset}. An issue that does not exist, and one the " +
			"caller may not see, are the same 404 ISSUE_NOT_FOUND.",
		Handler:  (&Server{Server: s}).listIssueConstraintsV2,
		Resource: "constraints", Kind: core.KindCollectionForAPI,
		Query: issueConstraintsV2Query{}, List: core.ListBoundsForAPI{Whole: true},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[constraintRead]{}},
		Refusals:    core.ListRefusals(documentkit.IssueMissingRefusal),
		RefusalForm: core.RefusalProblem,
	}
})
