package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/messages", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Read:  s.declaredRead("GET /api/v1/issues/{key}/messages"),
		Description: "List an issue's message threads, oldest first: the root messages of the issue, a targeted one " +
			"listed like any other. It holds a post that was a message, and a post to a recipient that came through a message route; every other comment is on GET /api/v2/issues/{key}/comments alone. " + messageThreadText + " limit 1 to 200 (default 50) and offset; {items, total, " +
			"limit, offset}. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  s.listIssueMessagesV2,
		Resource: "messages", Kind: kindCollection, Key: "{id}",
		Query:    issueMessagesV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[messageThreadV2]{}},
		Refusals: listRefusals(issueMissingRefusal),
	}
})
