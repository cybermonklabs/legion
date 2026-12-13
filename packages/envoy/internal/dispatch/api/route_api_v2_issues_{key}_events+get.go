package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/events", Auth: authAny, Versions: onlyV2,
		Read: answersAtACut(declaredRead("GET /api/v1/issues/{key}/events"), "At a cut the route pages only the events written at or before the cut, "+
			"by seq as now, under an ETag over the cut and the bytes the answer sends. An after above the issue's last seq at the cut is 400 "+
			"POSITION_INVALID, and an issue made after the cut is 404 ISSUE_NOT_FOUND. "+asOfEventLogAtACut),
		Description: "Page an issue's event log. " + ownerLogText + " The answer carries an ETag over the issue's event " +
			"sequence, the query, the caller and what decides the documents the page's texts resolve against; " +
			"If-None-Match answers 304. An event's actor carries proven: true when the write's " +
			"credential proved it (a browser's person, a broker-issued token's session), and no proven when the request " +
			"only named it. " + eventDocumentsText + " 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  s.listIssueEventsV2,
		Resource: "events", Kind: kindLog, Position: seqPosition,
		Query:    ownerEventsV2Query{},
		List:     listBounds{Default: maxEventPage, Max: maxEventPage},
		Shape:    routeShape{Status: http.StatusOK, Response: page[scopedEvent]{}},
		Refusals: listRefusals(positionRefusal, issueMissingRefusal),
	}
})
