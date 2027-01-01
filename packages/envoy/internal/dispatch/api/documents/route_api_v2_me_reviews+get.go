package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/ownhistory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/reviews", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Read:  core.ReadNoHistory,
		Description: "The caller's document reviews made without an approval ask, and the reviews that a parent " +
			"architect made on documents of issues assigned to the caller, newest first by created_at. A review " +
			"made through an ask is an answer, which GET /api/v2/me/answers lists. Needs the person scope. Each item " +
			"carries the review's id, document, version, state, actor with its recorded act, reason and created_at, and " +
			"ref, the link to the document's version. An item on an issue's document carries project and root: the topmost " +
			"issue above it before the first one that the caller may not read, and the issue itself where it has no parent " +
			"that they may read. It is the same where the root filter names an intermediate issue. What stands in a " +
			"project that the caller may not read is in neither items nor total. The root filter stops at an issue there " +
			"and leaves out everything below it, and root= of such an issue answers as for an issue that does not exist. " +
			"parent_issue_key is left out where the caller may not read that issue, and an agent of a project that they " +
			"may not read is shown as the actor of kind system with id dispatch. " +
			ownhistory.V2QueryDescription + " limit is an integer from 1 to 200 (default 50) and offset an integer of 0 " +
			"or more, and any other value is 400 INVALID_LIMIT or INVALID_OFFSET. The answer is {items, total, limit, offset}, total exact also on a page past the last item.",
		Handler:  (&Server{Server: s}).listMyReviewsV2,
		Resource: "reviews", Kind: routing.KindCollection,
		TimeFields:  []string{"created_at"},
		Query:       ownhistory.V2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[MyReviewRead]{}},
		List:        routing.ListBounds{Default: ownhistory.DefaultLimit, Max: ownhistory.MaxLimit},
		Refusals:    core.ListRefusals(ownhistory.V2FiltersRefusal),
		RefusalForm: routing.RefusalProblem,
	}
})
