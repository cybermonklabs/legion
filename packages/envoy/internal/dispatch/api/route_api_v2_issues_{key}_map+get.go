package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/map", Auth: authAny,
		Description: "Read the map of one issue tree in one request: drawn cards in lanes, their arrows, and the outside issues the cards wait on. " +
			"The cards are the issue's children and grandchildren, at most 200; more answer too_many.cards and empty lanes, arrows and outside lists. " +
			"The read walks at most 10,000 descendants to find their links; more answer 422 MAP_TOO_LARGE with found, the count read before stopping, and limit, the bound. " +
			"A missing issue is 404 ISSUE_NOT_FOUND.",
		Handler:  s.getIssueMap,
		Read:     readNoHistory,
		Resource: "map", Kind: kindSingleton,
		Shape: routeShape{Status: http.StatusOK, Response: issueMapResponse{}, Refusals: []routeAnswer{
			{Status: http.StatusUnprocessableEntity, Body: issueMapTooLarge{}},
		}},
		Refusals: []apicode.Refusal{issueMissingRefusal, {Condition: apicode.MapWalkTooLarge, Code: apicode.MapTooLarge}},
	}
})
