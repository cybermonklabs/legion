package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/subscribers", Caller: callerRule{Kind: callerPerson}, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/issues/{key}/subscribers"),
		Description: "The sessions subscribed to an issue's topics (the person scope), newest heartbeat first: " +
			"removable false where only a " +
			"broader topic matches, which via names. limit 1 to 200 (default 50) and offset; {items, total, limit, " +
			"offset}. 503 ENVOY_UNAVAILABLE or ENVOY_REFILLING when the listener cannot answer; 404 ISSUE_NOT_FOUND.",
		Handler:  s.listIssueSubscribersV2,
		Resource: "subscribers", Kind: kindCollection, Key: "{session_id}",
		Query:    issueSubscribersV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[subscriber]{}},
		Refusals: listRefusals(envoyListenerRefusals(issueMissingRefusal)...),
	}
})
