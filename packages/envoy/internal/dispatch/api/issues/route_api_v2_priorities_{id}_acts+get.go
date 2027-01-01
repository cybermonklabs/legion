package issues

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/priorities/{id}/acts", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Read:  s.DeclaredRead("GET /api/v1/priorities/{id}/history"),
		Description: "One priority's own acts. " +
			"field is what was stated - title, description, owner and rank, state (live when " +
			"it was made, gone when it was deleted) and visibility; advances is the relation an issue states on it. " +
			"value is what an attribute write wrote and is empty on an advances act; issue is the issue at the other end " +
			"of an advances act and is empty on an attribute write; asserted is false on the act that retracted an " +
			"advances and true on the others. sort=-at, the default, lists the newest first, and sort=at the oldest. A " +
			"deleted priority still answers its acts, the delete its newest. An act on an " +
			"issue that the caller may not see is not shown and not counted. limit 0 to 200 (default 50); limit=0 answers " +
			"the total alone. next is the address of the next page, to be sent as it stands, and null on the last page. " +
			"An act written while a reader follows the pages can be missing, and no act comes twice. offset skips that " +
			"many acts, and a request with page_token takes none. 404 PRIORITY_NOT_FOUND for an id no priority carries.",
		Handler:  (&Server{Server: s}).listPriorityActsV2,
		Resource: "acts", Kind: routing.KindCollection,
		Query:       priorityActsV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: priorityActPageV2{}},
		IDs:         &routing.IDRoute{Reason: "a priority id, a slug of its own and no uuid at all"},
		List:        routing.ListBounds{Default: routing.DefaultListLimit, Max: routing.MaxListLimit, Counts: true},
		Orders:      []keyset.Order{prioritystore.ActOrder},
		Refusals:    core.ListRefusals(append(slices.Clone(pageTokenRefusals), priorityMissingRefusal)...),
		RefusalForm: routing.RefusalProblem,
	}
})
