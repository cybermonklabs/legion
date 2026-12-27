package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/agents/{session_id}/messages",
	Caller:      callerRule{Kind: callerPerson},
	Sight:       sightUntilPrivate,
	Description: "A session's conversations, newest activity first: the newest fifty plus every unread one. Issue messages are listed only when the caller may read the issue's project. With root, only that conversation, outside the window too, under the same rule; a root outside this session's conversations, or on an issue whose project the caller may not read, answers an empty list.",
	Handler:     (*server).listAgentMessages,
	Successor:   successorIs(http.MethodGet, "/agents/{session_id}/messages"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []agentConversationRead{}, Params: agentMessagesQuery{}},
})
