package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/asks", Auth: authAny, Versions: onlyV2,
		Read: answersAtACut(declaredRead("GET /api/v1/issues/{key}/asks"), "At a cut the route lists the asks that existed then, "+
			"each at its newest state event at or before the cut, with its newest reply at the cut, by state and paged by limit and offset as now. "+
			"include=thread gives each thread as it stood at the cut. An issue made after the cut is 404 ISSUE_NOT_FOUND.",
			"include=mark", "state=resolved"),
		Description: "List an issue's asks, oldest first, each as GET /api/v2/asks answers it. state=all (the default), " +
			"open, answered or resolved. " + askRowText + " " + includedPageLimitText(v2AskList, issueAsksV2Query{}) +
			" {items, total, limit, offset}. last_reply is the newest comment on the ask, or null without replies. " +
			"include=thread adds replies, edits, answers, followers, claimant, route and route_holder. Without it, thread is omitted. " +
			"Thread answers are user-authored ask.answered events, oldest first. An event counts only when its user actor matches the answer's user. " +
			"For one ask and answer time, the earliest matching event counts, not a settlement's restored copy. " +
			"Thread and answer hydration is batched across the returned rows. The selector is include=thread, not thread=1. " +
			"404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  s.listIssueAsksV2,
		Resource: "asks", Kind: kindCollection, Key: "{id}",
		Query:       issueAsksV2Query{},
		List:        v2AskList,
		Shape:       routeShape{Status: http.StatusOK, Response: page[askV2]{}},
		Authorities: []authorityRule{askMarkAuthority},
		Refusals:    listRefusals(issueMissingRefusal, actingSessionMismatchRefusal),
	}
})
