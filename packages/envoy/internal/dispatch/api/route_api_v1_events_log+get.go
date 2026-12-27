package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const followerEventReadText = " In follower events, the response omits payload.session_id for a session the caller cannot see. " +
	"If payload.by is that session, the response omits it. If actor is that session, the response leaves its kind and id blank. " +
	"Both fields omit acting-session details for that session. Reply events omit hidden sessions from ask_sessions."

const issueEventETagText = " For a current page whose follower content can change with visibility, the ETag is based on the " +
	"response bytes after filtering. On other current pages it uses the issue's event sequence, the paging query, the caller and what decides the documents the page's texts resolve against. A matching If-None-Match returns 304."

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/events/log",
	Auth:    authAny,
	Sight:   sightUntilPrivate,
	Description: "Page the whole event log by id, whatever owns each event (an issue, a document, a project or none): the events with id > after (default 0), oldest first, at most limit (1 to 1000, default 1000). An event's actor carries proven: true when the write's credential proved it (a browser's person, a broker-issued token's session), and no proven when the request only named it." +
		" Each event has the same shape as in the issue and document event lists. An invalid after or limit " +
		"returns 400 INVALID_QUERY." + followerEventReadText,
	Handler:   (*server).listEventLog,
	Successor: successorIs(http.MethodGet, "/events"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route pages only the events written at or before the cut, and no page reaches past the largest id among them. " + asOfEventLogAtACut, WriteNote: "Writes nothing itself. Reading the safe horizon (events.Horizon) may start the horizon's observation, which runs on a goroutine of its own and writes event_horizon on a context of its own (writePersisted), at most once a second, after the readers that joined the observation have their answer and before the reader that started it has its own: the server's write for every reader of the event log alike, not this request's."},
	Shape:     routeShape{Status: http.StatusOK, Response: []model.Event{}, Params: eventLogQuery{}},
})
