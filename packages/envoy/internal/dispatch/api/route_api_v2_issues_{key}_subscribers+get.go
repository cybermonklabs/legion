package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/subscribers", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/issues/{key}/subscribers"),
		Description: "The sessions subscribed to an issue's topics, newest heartbeat first, for every authenticated " +
			"caller that sees the issue's project, but no session that holds a Legion role of a project the caller " +
			"does not see, or that the listener's Legion agent registry names an agent of one, a stopped agent's " +
			"included: removable false where only a " +
			"broader topic matches, which via names. limit 1 to 200 (default 50) and offset; {items, total, limit, " +
			"offset}. 503 ENVOY_UNAVAILABLE or ENVOY_REFILLING when the listener cannot answer; 404 ISSUE_NOT_FOUND " +
			"for an issue that does not exist or is of a project the caller does not see.",
		Handler:  s.listIssueSubscribersV2,
		Resource: "subscribers", Kind: kindCollection, Key: "{session_id}",
		Query:    issueSubscribersV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[subscriber]{}},
		Refusals: listRefusals(envoyListenerRefusals(issueMissingRefusal)...),
	}
})
