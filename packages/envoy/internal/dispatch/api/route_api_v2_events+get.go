package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/events", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/events/log"),
		Description: "Page the event log, whatever owns each event (an issue, a document, a project or none), read up to the " +
			"log's safe horizon. Position: id, each " +
			"event's id. after=<id> keeps the events above it and before=<id> those below it; sort=id (the default, oldest " +
			"first) or -id, and with no sort a before alone reads down from it, newest first. limit 1 to 1000 (default 1000) " +
			"and offset; {items, total, limit, offset}, and total is null on this route and on the caller's dismissed threads " +
			"(GET /api/v2/me/threads?state=dismissed): counting the log costs about ten " +
			"times its page for a reader near the oldest event (measured 2026-11-16), so a reader pages by after until a page " +
			"comes back short. For a reader who does not see every project, read-time masks can leave events out: limit and " +
			"offset count the events that reader is answered, and additional reads continue in the page's direction, never past " +
			"the horizon, until the page holds limit events, so a short page is still the last; its offset reads through every " +
			"event before it, so it walks the log more cheaply by after or before. An after above the highest " +
			"event id written, or an after or a before that is no integer of 0 " +
			"or more, is 400 POSITION_INVALID naming the parameter and id. An event's actor carries proven: true when the " +
			"credential of the write it records proved it (a browser's person, a broker-issued token's session), and no " +
			"proven when the request only named it or the event was written before Dispatch recorded the mark.",
		Handler:  s.listEventLogV2,
		Resource: "events", Kind: kindLog, Position: eventIDPosition,
		Query:    eventLogV2Query{},
		List:     listBounds{Default: maxEventReplay, Max: maxEventReplay},
		Shape:    routeShape{Status: http.StatusOK, Response: logPage[model.Event]{}},
		Refusals: listRefusals(positionRefusal),
	}
})
