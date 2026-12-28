package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/agents/{session_id}/comments", Caller: callerRule{Kind: callerPerson},
		Sight: sightUntilPrivate,
		Read:  readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
		Description: "A session's conversations, which need the person scope, the one that moved last first: every root " +
			"post to the session - its direct posts, broadcast copies among them, each comment that mentions " +
			"session:<id>, with or without an attempt, and each comment one of whose attempts reached the session. Each " +
			"row is the root post's own fields at top level with its attempts, replies, oldest first, unread, whether " +
			"the conversation holds a reply the reader has not read, and send_request_key, the request key of the " +
			"person's own Send, to that person alone. unread=true keeps the unread conversations; limit 1 to 200 " +
			"(default 50) and offset. An issue's or a document's comment is listed under its own project's read rule.",
		Handler:  s.listAgentComments,
		Resource: "comments", Kind: kindCollection, Key: "{id}",
		Query:    agentCommentsQuery{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[agentCommentRow]{}},
		Refusals: listRefusals(sessionIDMalformedRefusal),
	}
})
