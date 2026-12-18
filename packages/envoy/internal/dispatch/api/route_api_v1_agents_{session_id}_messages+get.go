package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/agents/{session_id}/messages",
	Caller:      callerRule{Kind: callerPerson},
	Sight:       sightUntilPrivate,
	Description: "A session's targeted messages, newest first.",
	Handler:     (*server).listAgentMessages,
	Successor:   successorIs(http.MethodGet, "/agents/{session_id}/messages"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []agentConversationRead{}},
})
