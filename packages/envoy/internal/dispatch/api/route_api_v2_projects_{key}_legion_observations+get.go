package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/legion/observations", Caller: callerRule{Kind: callerSignedIn},
		OwnerRules: []store.OwnerRule{store.OwnerFiltersIssueKeys},
		Sight:      sightPath,
		Read:       readNoHistory,
		Description: "Recorded Legion field changes, without calling a daemon or writing state. Stored history stays readable without a configured daemon. " +
			"Required RFC3339 from and to select [from,to): from is inclusive, to exclusive, equal bounds select nothing, and reversed bounds are refused. " +
			"Stored times have microsecond precision: each bound is rounded upward to a microsecond for comparison, preserving exact half-open boundaries with finer fractional seconds. " +
			"Optional compare_from and compare_to must be paired and select the union of both half-open windows, with overlapping rows returned once. " +
			"Optional issue and field are exact filters on both windows, with no trimming or normalization; absent issue selects all issues and present issue= selects the project-level empty key. " +
			"Unknown issues and fields remain readable. Values stay JSON, including strings, numbers, booleans, arrays, objects and null tombstones. " +
			"Each item contains only issue, field, value and observed_at, ordered by observed_at then internal insertion id, both ascending; id is not exposed. " +
			"The response is {items,total,limit,offset}, with items always an array, total counting the full matching union before SQL paging, limit 1 to 1000 (default 1000), and offset 0 or more (default 0). " +
			"An empty or out-of-range page retains total and items []. The count and page use separate read-committed statements, not a shared snapshot across counts or requests; late inserts can shift offset pages. " +
			"For completeness, restart the same bounded window and deduplicate by (issue,field,observed_at). This returns recorded changes only, with no automatic opening snapshot or invented state. " +
			"A caller who may not see every project reads no change of an issue that they may not see, and total leaves it out. A change after which a value reads to them as it did before is left out in the same way. For them a value leaves out each issue that they may not see and each member that Dispatch does not know, and it is null where it names an ask or a tree that they may not see, or where Dispatch cannot read it as its field's known form. " +
			"An admission gives them no p0Holders, whether or not a holder is hidden: the board's header counts those that they may see. " +
			"400 INVALID_QUERY for missing, empty, malformed or reversed windows, an incomplete comparison pair, malformed query encoding or repeated window/filter keys; " +
			"400 INVALID_LIMIT or INVALID_OFFSET for invalid or repeated paging; 400 INVALID_PROJECT for a malformed project key, and 404 PROJECT_NOT_FOUND for an unknown project.",
		Handler:    s.listLegionObservations,
		Query:      legionObservationsQuery{},
		Shape:      routeShape{Status: http.StatusOK, Response: page[legionObservationItem]{}},
		OfINFRA979: true,
	}
})
