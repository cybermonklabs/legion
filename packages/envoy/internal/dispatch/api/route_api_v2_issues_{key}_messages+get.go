package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/messages", Auth: authAny, Versions: onlyV2,
		Read: answersAtACut(declaredRead("GET /api/v1/issues/{key}/messages"), "At a cut the route lists the message threads that existed then, "+
			"each message with the text that it had at the cut, paged by limit and offset as now. "+
			"An issue made after the cut is 404 ISSUE_NOT_FOUND. "+asOfDeletedMessageAtACut),
		Description: "List an issue's message threads, oldest first: the root messages of the issue, a targeted one " +
			"listed like any other. " + messageThreadText + " limit 1 to 200 (default 50) and offset; {items, total, " +
			"limit, offset}. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  s.listIssueMessagesV2,
		Resource: "messages", Kind: kindCollection, Key: "{id}",
		Query:    issueMessagesV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[messageThreadV2]{}},
		Refusals: listRefusals(issueMissingRefusal),
	}
})
