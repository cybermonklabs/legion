package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/events/log",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightOpenOnly,
	Description: "Page the whole event log by id, whatever owns each event (an issue, a document, a project or none): the events with id > after (default 0), oldest first, at most limit (1 to 1000, default 1000). Where a project is hidden from the caller, the page leaves out its events, each event that names an issue of it as its second issue (a child event, result.recorded and result.retracted), each event of a direct conversation whose message the caller may not read, and each mark on an agent that the caller may not see, unless the caller made it and reads at their own sign-in. An event it keeps names no issue, document or check result of that project. An agent of the project stays named by its session id as an event's author and in a delivery; as a follower, a holder of a role or the session of a step its id is blank or gone. An answer in a direct conversation leaves out the words of the message that it answers where the caller may not read that message. An event's actor carries proven: true when the write's credential proved it (a browser's person, a broker-issued token's session), and no proven when the request only named it." +
		" Each event has the same shape as in the issue and document event lists. An invalid after or limit " +
		"returns 400 INVALID_QUERY. " + directConversationEventsText + controllerFeedEventsText,
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).listEventLog(arg0, arg1)
	},
	Successor:    core.SuccessorIs(http.MethodGet, "/events"),
	Read:         routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: "At a cut the route pages only the events written at or before the cut, and no page reaches past the largest id among them. " + core.AsOfEventLogAtACut, WriteNote: "Writes nothing itself. Reading the safe horizon (events.Horizon) may start the horizon's observation, which runs on a goroutine of its own and writes event_horizon on a context of its own (writePersisted), at most once a second, after the readers that joined the observation have their answer and before the reader that started it has its own: the server's write for every reader of the event log alike, not this request's."},
	Shape:        core.RouteShape{Status: http.StatusOK, Response: []model.Event{}, Params: eventLogQuery{}},
	AbsentFields: asof.EventLogFields(),
	OwnerRules:   []ownerrule.Rule{store.OwnerJudgesChecks},
})
