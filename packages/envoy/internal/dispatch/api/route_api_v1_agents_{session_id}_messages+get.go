package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/agents/{session_id}/messages", SessionPath: "session_id",
	Auth:        authAny,
	Sight:       SightUntilPrivate,
	Description: "A session's conversations, newest activity first. Issue messages are listed only when the caller may read the issue's project.",
	Handler:     (*server).listAgentMessages,
	Successor:   successorIs(http.MethodGet, "/agents/{session_id}/messages"),
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []agentConversationRead{}},
})
