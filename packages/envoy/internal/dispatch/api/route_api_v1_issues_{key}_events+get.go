package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}/events",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	Description: "Page an issue's event log (after, before, ids, order, limit, exclude_types); after and before are positions in its event sequence from 0 to 2147483647 (the largest the store holds), and any other is 400 INVALID_QUERY. exclude_types is at most 50 comma-separated event types the page leaves out before limit counts it; a blank exclude_types leaves out none, and an unknown type or an empty item in the list is 400 INVALID_QUERY. For a caller who sees every project, the answer carries an ETag over the issue's event sequence, the paging query, the caller and what decides the documents the page's texts resolve against. For another full member the server reads the page again on each request and the ETag covers the answer's bytes. A limited member's answer carries none. If-None-Match answers 304. An event's actor carries proven: true when the write's credential proved it (a browser's person, a broker-issued token's session), and no proven when the request only named it. " + eventDocumentsText + limitedEventAudience + childEventFeedDescription,
	Handler:     (*server).listIssueEvents,
	Successor:   successorIs(http.MethodGet, "/issues/{key}/events"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route pages only the events written at or before the cut. For callers who are not limited members, the ETag covers the cut and the answer's own bytes. " + asOfEventLogAtACut},
	Shape:       routeShape{Status: http.StatusOK, Response: []scopedEvent{}, Params: eventListQuery{}},
})
