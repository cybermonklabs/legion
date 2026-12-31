package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/reviews", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI,
		Read:  core.ReadNoHistory,
		Description: "The caller's document reviews made without an approval ask, and the reviews that a parent " +
			"architect made on documents of issues assigned to the caller, newest first by created_at. A review " +
			"made through an ask is an answer, which GET /api/v2/me/answers lists. Needs the person scope. Each item " +
			"carries the review's id, document, version, state, actor with its recorded act, reason and created_at, and " +
			"ref, the link to the document's version. An item on an issue's document carries project and root, the root " +
			"of the issue's whole tree also where the root filter names an intermediate issue, and no root where the " +
			"caller may not read that issue. What stands in a project that the caller may not read is in neither items " +
			"nor total, and root= of an issue there answers as for an issue that does not exist. " +
			ownhistory.V2QueryDescription + " limit 1 to 200 (default 50) and offset; {items, total, limit, offset}, " +
			"total exact also on a page past the last item.",
		Handler:  (&server{Server: s}).listMyReviewsV2,
		Resource: "reviews", Kind: core.KindCollectionForAPI,
		TimeFields:  []string{"created_at"},
		Query:       ownhistory.V2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[core.MyReviewRead]{}},
		List:        core.ListBoundsForAPI{Default: ownhistory.DefaultLimit, Max: ownhistory.MaxLimit},
		Refusals:    core.ListRefusals(ownhistory.V2FiltersRefusal),
		RefusalForm: core.RefusalProblem,
	}
})
