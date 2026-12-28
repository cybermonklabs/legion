package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/agents/{session_id}/unsubscribe-requests", Caller: callerRule{Kind: callerNamedSession}, Versions: onlyV2,
		Sight: sightOwn, Read: readNoHistory,
		Description: "The open unsubscribe requests of the session the path names, the oldest first by requested_at, " +
			"then by event id: event_id, the id the request's message has on Envoy (dispatch-<number>), topics, the " +
			"topics whose follow the session's own program is asked to end, and requested_at. A request stays open " +
			"until the program reports it with PUT .../{event_id}/report, which takes it out of the list and moves the " +
			"later ones up, so a program reads every page before its first report. A session reads its own requests of every " +
			"project, those its credential does not name and private ones it cannot see included, so topics can name " +
			"such a project. Under a bearer credential, for the session itself alone: a credential that proves another " +
			"session and a person's cookie are 403 SESSION_SCOPE. A credential that proves no session reads as the " +
			"session the path names, and is 403 SESSION_SCOPE where session= names another. Where the credential " +
			"proves the session, a session= that names another is 403 ACTOR_SESSION_MISMATCH. limit 1 to 200 " +
			"(default 50) and offset. A session_id that is no session id is 400 INVALID_SESSION_ID.",
		Handler:  s.listUnsubscribeRequestsV2,
		Resource: "unsubscribe-requests", Kind: kindCollection, Key: "{event_id}", TimeFields: []string{"requested_at"},
		Query:     unsubscribeRequestsV2Query{},
		Shape:     routeShape{Status: http.StatusOK, Response: page[unsubscribeRequest]{}},
		NoCommand: "program-only:unsubscribe-requests",
		Refusals: listRefusals(sessionIDMalformedRefusal, unsubscribeRequestNotTheSessionRefusal,
			actingSessionMismatchRefusal),
	}
})
