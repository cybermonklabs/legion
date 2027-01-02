package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/events", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Read: core.AnswersAtACut(s.DeclaredRead("GET /api/v1/events/log"), "At a cut the route pages only the events written at or before the cut, and no page reaches past the largest id among them. "+
			"An after at or above that id answers no items, however far above it is: the answer does not say how far the log reaches now. "+core.AsOfEventLogAtACut),
		Description: "Page the event log, whatever owns each event (an issue, a document, a project or none), read up to the " +
			"log's safe horizon. Where a project is hidden from the caller, the page leaves out its events, each event that names " +
			"an issue of it as its second issue (a child event, result.recorded and result.retracted), each event of a direct " +
			"conversation whose message the caller may not read, and each mark on an agent that the caller may not see, unless " +
			"the caller made it and reads at their own sign-in. An event it keeps names no issue, document or check result of that " +
			"project. An agent of the project stays named by its session id as an event's author and in a delivery; as a follower, " +
			"a holder of a role or the session of a step its id is blank or gone. An answer in a direct conversation leaves out the " +
			"words of the message that it answers where the caller may not read that message. Position: id, each " +
			"event's id. after=<id> keeps the events above it and before=<id> those below it; sort=id (the default, oldest " +
			"first) or -id, and with no sort a before alone reads down from it, newest first. limit 1 to 1000 (default 1000) " +
			"and offset; {items, total, limit, offset}, and total is null on this route and on the caller's dismissed threads " +
			"(GET /api/v2/me/threads?state=dismissed): counting the log costs about ten " +
			"times its page for a reader near the oldest event (measured 2026-11-16), so a reader pages by after until a page " +
			"comes back short. An after above the highest event id written, or an after or a before that is no integer of 0 " +
			"or more, is 400 POSITION_INVALID naming the parameter and id. An event's actor carries proven: true when the " +
			"credential of the write it records proved it (a browser's person, a broker-issued token's session), and no " +
			"proven when the request only named it or the event was written before Dispatch recorded the mark. " +
			directConversationEventsText + controllerFeedEventsText,
		Handler:  (&Server{Server: s}).listEventLogV2,
		Resource: "events", Kind: routing.KindLog, Position: eventIDPosition,
		Query:        eventLogV2Query{},
		List:         routing.ListBounds{Default: core.MaxEventReplay, Max: core.MaxEventReplay},
		Shape:        core.RouteShape{Status: http.StatusOK, Response: core.LogPage[model.Event]{}},
		AbsentFields: asof.EventLogFields("/items/*"),
		Refusals:     core.ListRefusals(core.PositionRefusal),
	}
})
