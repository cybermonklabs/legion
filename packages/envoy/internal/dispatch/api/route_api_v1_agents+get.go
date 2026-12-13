package api

import (
	"fmt"
	"net/http"
	"time"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/agents",
	Auth:    authAny,
	Description: fmt.Sprintf("Live sessions with roles, capabilities, open asks, and last activity, from "+
		"Dispatch's shared copy of the Envoy listener's session list, at most %d s old. "+
		"The response includes live and unresponsive Envoy sessions. Each row has session_id, title, dir, "+
		"machine_id, roles, capabilities, and last_seen. Rows sort by latest heartbeat first, then by "+
		"session_id. last_activity is the time of the session's newest event, and last_activity_issue and "+
		"last_activity_type say where it is: that event's issue (absent for a document on no issue) and its "+
		"type, both absent for a session with no event. ?limit= answers that many of the newest seen alone, "+
		"reading the open asks and last activity of those alone (400 INVALID_QUERY for anything but a whole "+
		"number of 1 or more); without it every session is listed. The command bar's roster read "+
		"(read_roster) sends limit=%d, so a run's read of a roster of any size loads no more rows than it "+
		"answers. If the listener's session list is still refilling, the route returns 503 ENVOY_REFILLING. "+
		"Retry-After is the listener's value, or %s seconds if it did not send one. If the listener is "+
		"unreachable, the route returns 503 ENVOY_UNAVAILABLE. Dispatch can reuse the refusal for up to %d "+
		"seconds without calling the listener again. Neither refusal is an empty list.",
		wholeDurationUnits(routeRosterTTL, time.Second), goingReadSessionMax, envoyRefillingRetryAfter,
		wholeDurationUnits(routeRosterSilenceTTL, time.Second)),
	Handler:   (*server).listAgents,
	Successor: successorIs(http.MethodGet, "/agents"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{
		Status: http.StatusOK, Response: []agentResponse{}, Params: agentListQuery{},
		TaggedAtV1: "A page that reads every session polls this list while it is open. Each row carries its " +
			"session's last_seen, which every heartbeat moves, and its last activity and open asks, so a poll " +
			"that names the tag of the list it holds is answered 304 with no body only while no session joined, " +
			"left, or moved one of those.",
	},
})
