package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/events", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightUntilPrivateForAPI,
		Read:  s.DeclaredRead("GET /api/v1/events/log"),
		Description: "Page the event log, whatever owns each event (an issue, a document, a project or none), read up to the " +
			"log's safe horizon. Position: id, each " +
			"event's id. after=<id> keeps the events above it and before=<id> those below it; sort=id (the default, oldest " +
			"first) or -id, and with no sort a before alone reads down from it, newest first. ids=<id>,<id>... (at most 50) keeps " +
			"those events alone, and a request with ids does not stop before an open write: it gives each event that ids names whose own " +
			"write has ended. One whose own write is still open is left out as an unknown id is, so ask for that id again. An id of an " +
			"event that the caller may not see, or outside after or before, is left out too. More than 50 ids are 400 CAP_EXCEEDED. " +
			"limit 1 to 1000 (default 1000) " +
			"and offset; {items, total, limit, offset}, and total is null on this route and on the caller's dismissed threads " +
			"(GET /api/v2/me/threads?state=dismissed): counting the log costs about ten " +
			"times its page for a reader near the oldest event (measured 2026-11-16), so a reader pages by after until a page " +
			"comes back short. An after above the highest event id written, or an after or a before that is no integer of 0 " +
			"or more, is 400 POSITION_INVALID naming the parameter and id. An event's actor carries proven: true when the " +
			"credential of the write it records proved it (a browser's person, a broker-issued token's session), and no " +
			"proven when the request only named it or the event was written before Dispatch recorded the mark. " +
			directConversationEventsText + controllerFeedLogDescription + controllerFeedIDsText,
		Handler:  (&Server{Server: s}).listEventLogV2,
		Resource: "events", Kind: core.KindLogForAPI, Position: eventIDPosition,
		Query:       eventLogV2Query{},
		List:        core.ListBoundsForAPI{Default: core.MaxEventReplay, Max: core.MaxEventReplay},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.LogPage[model.Event]{}},
		Refusals:    core.ListRefusals(core.PositionRefusal, core.ValuePastBoundRefusal),
		RefusalForm: core.RefusalProblem,
	}
})
