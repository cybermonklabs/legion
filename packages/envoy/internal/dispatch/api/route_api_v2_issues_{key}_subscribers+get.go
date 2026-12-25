package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/subscribers", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Read:  declaredRead("GET /api/v1/issues/{key}/subscribers"),
		Description: "Sessions subscribed to an issue's topics whose proved registrations the caller can reach, " +
			"newest heartbeat first. A broader topic alone makes removable false and appears in via. " +
			"limit 1 to 200 (default 50) and offset. The response is {items, total, limit, offset}, with total " +
			"counting only visible sessions. If the listener cannot answer, Dispatch returns 503 ENVOY_UNAVAILABLE " +
			"or ENVOY_REFILLING. An issue that does not exist or whose project the caller cannot see is 404 ISSUE_NOT_FOUND.",
		Handler:  s.listIssueSubscribersV2,
		Resource: "subscribers", Kind: kindCollection, Key: "{session_id}",
		Query:    issueSubscribersV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[subscriber]{}},
		Refusals: listRefusals(envoyListenerRefusals(issueMissingRefusal)...),
	}
})
