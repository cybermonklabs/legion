package nodes

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/map", Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Internal: core.InternalAddress{Programs: []core.Program{core.WebPage}},
		Sight:    routing.SightPath, OnRequestPool: true, OwnerRules: []ownerrule.Rule{store.OwnerReadsIssueInheritance},
		Description: "Read the map of one issue tree in one request: drawn cards in lanes, their arrows, and the outside issues the cards wait on. " +
			"The cards are the issue's children and grandchildren, at most 200; more answer too_many.cards and empty lanes, arrows and outside lists. " +
			"Each drawn issue carries its status, claim, own and resolved priority, the resolved priority's source issue " +
			"(priority_from), subtree done/total counts and newest change. Blocked-by links and the stored qualified needs of " +
			"the selected plans, from the whole subtree, give the arrows and outside issues. An arrow of plan needs states " +
			"kind plan_needs, and an outside issue names the cards whose plan needs wait on it in plan_needed_by. " +
			"Within a lane, cards in loops of lifted arrows share a column and name their group. " +
			"The read walks at most 10,000 descendants to find their links; more answer 422 MAP_TOO_LARGE with found, the count read before stopping, and limit, the bound. " +
			"The walk reads one descendant past that bound and stops there. " +
			"A missing issue is 404 ISSUE_NOT_FOUND.",
		Handler:  (&Server{Server: s}).getIssueMap,
		Read:     core.ReadNoHistory,
		Resource: "map", Kind: routing.KindSingleton,
		Shape: core.RouteShape{Status: http.StatusOK, Response: issueMapResponse{}, Refusals: []routing.StatusBody{
			{Status: http.StatusUnprocessableEntity, Body: issueMapTooLarge{}},
		}},
		Refusals: []apicode.Refusal{documentkit.IssueMissingRefusal, {Condition: apicode.MapWalkTooLarge, Code: apicode.MapTooLarge}},
	}
})
