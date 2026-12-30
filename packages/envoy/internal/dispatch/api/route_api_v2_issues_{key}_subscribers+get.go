package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/subscribers", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Read:  s.declaredRead("GET /api/v1/issues/{key}/subscribers"),
		Description: "The sessions subscribed to an issue's topics, and each session with an open unsubscribe request on " +
			"the issue that Envoy still knows, newest heartbeat first, for every authenticated " +
			"caller that sees the issue's project: unsubscribe_requested true only for a session with such a request, " +
			"removable false where only a broader topic matches and no such request is open, and via the first " +
			"broader topic that matches, also beside one of the issue's own. A session the caller may not see has " +
			"no title and no state, is not live, and has as last_seen the time of its newest such request, else 0. " +
			"limit 1 to 200 (default 50) and offset; {items, total, limit, offset}. 503 ENVOY_UNAVAILABLE or ENVOY_REFILLING when the listener cannot answer; 404 ISSUE_NOT_FOUND " +
			"for an issue that does not exist or is of a project the caller does not see.",
		Handler:  s.listIssueSubscribersV2,
		Resource: "subscribers", Kind: kindCollection, Key: "{session_id}",
		Query:       issueSubscribersV2Query{},
		Shape:       routeShape{Status: http.StatusOK, Response: page[subscriber]{}},
		Refusals:    listRefusals(envoyListenerRefusals(issueMissingRefusal)...),
		RefusalForm: RefusalProblem,
	}
})
