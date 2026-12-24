package issuemap

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apiroute"
	"github.com/sjawhar/envoy/internal/dispatch/api/issuemaplayout"
)

func Route(handler http.HandlerFunc) apiroute.Row {
	return apiroute.Row{
		Method: http.MethodGet, Pattern: "/issues/{key}/map", Auth: apiroute.AuthAny,
		Sight: apiroute.SightPath,
		Description: "Read the map of one issue tree in one request: drawn cards in lanes, their arrows, and the outside issues the cards wait on. " +
			"The cards are the issue's children and grandchildren, at most 200; more answer too_many.cards and empty lanes, arrows and outside lists. " +
			"Each drawn issue carries its status, claim, own and resolved priority, the resolved priority's source issue " +
			"(priority_from), subtree done/total counts and newest change. Blocked-by links from the whole subtree give " +
			"the arrows and outside issues. Within a lane, cards in loops of lifted arrows share a column and name their group. " +
			"The read walks at most 10,000 descendants to find their links; more answer 422 MAP_TOO_LARGE with found, the count read before stopping, and limit, the bound. " +
			"The walk reads one descendant past that bound and stops there. " +
			"A missing issue is 404 ISSUE_NOT_FOUND.",
		Handler:  handler,
		Read:     apiroute.ReadNoHistory,
		Resource: "map", Kind: apiroute.KindSingleton,
		Shape: apiroute.Shape{Status: http.StatusOK, Response: issuemaplayout.IssueMapResponse{}, Refusals: []apiroute.Answer{
			{Status: http.StatusUnprocessableEntity, Body: issueMapTooLarge{}},
		}},
		Refusals: []apicode.Refusal{
			{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
			{Condition: apicode.MapWalkTooLarge, Code: apicode.MapTooLarge},
		},
	}
}
