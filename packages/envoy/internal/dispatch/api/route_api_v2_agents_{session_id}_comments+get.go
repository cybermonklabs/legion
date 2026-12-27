package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/agents/{session_id}/comments", Caller: callerRule{Kind: callerSignedIn},
		Sight: sightUntilPrivate,
		Read:  readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
		Description: "A session's conversations, the one that moved last first: every root post to the session - its " +
			"direct posts, broadcast copies among them, each comment that mentions session:<id>, with or without an " +
			"attempt, and each comment one of whose attempts reached the session. Each row is the root post's own " +
			"fields at top level with its attempts, replies, oldest first, unread, whether the conversation holds a " +
			"reply the reader has not read, and send_request_key, the request key of the person's own Send, to that " +
			"person alone. unread=true keeps the unread conversations; limit 1 to 200 (default 50) and offset. The " +
			"person scope reads any session's list. A credential without it reads the list of the session it proves, " +
			"never one a session parameter names: a parameter naming another session is 403 ACTOR_SESSION_MISMATCH, " +
			"a credential that proves no session 400 SESSION_REQUIRED, and one that proves another session than the " +
			"path's 403 THREAD_FORBIDDEN; such a credential lists a post of no issue and no document only where its " +
			"session owns it or wrote in it. An issue's or a document's comment is listed under its own project's " +
			"read rule.",
		Handler:  s.listAgentComments,
		Resource: "comments", Kind: kindCollection, Key: "{id}",
		Query: agentCommentsQuery{},
		Shape: routeShape{Status: http.StatusOK, Response: page[agentCommentRow]{}},
		Refusals: listRefusals(
			directThreadNoSessionRefusal, directThreadOutsideRefusal, actingSessionMismatchRefusal,
			sessionIDMalformedRefusal,
		),
	}
})
