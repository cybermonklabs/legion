package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/events", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Read:  s.declaredRead("GET /api/v1/issues/{key}/events"),
		Description: "Page an issue's event log. " + ownerLogText + " For callers who are not limited members, the ETag covers the issue's event " +
			"sequence, the query, the caller and what decides the documents the page's texts resolve against. For a limited member the server recomputes the filtered page and tags the response bytes. " +
			"If-None-Match answers 304 on a match. An event's actor carries proven: true when the write's " +
			"credential proved it (a browser's person, a broker-issued token's session), and no proven when the request " +
			"only named it. " + eventDocumentsText + " 404 ISSUE_NOT_FOUND for an issue that does not exist." + limitedEventAudience + childEventFeedDescription,
		Handler:  s.listIssueEventsV2,
		Resource: "events", Kind: kindLog, Position: seqPosition,
		Query:       ownerEventsV2Query{},
		List:        listBounds{Default: maxEventPage, Max: maxEventPage},
		Shape:       routeShape{Status: http.StatusOK, Response: page[scopedEvent]{}},
		Refusals:    listRefusals(positionRefusal, issueMissingRefusal, eventIDsPastCapRefusal),
		RefusalForm: RefusalProblem,
	}
})
