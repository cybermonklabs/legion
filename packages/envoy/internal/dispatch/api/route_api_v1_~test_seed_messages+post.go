//go:build testhooks

package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/_test/seed/messages",
	Auth:        authAny,
	Description: "Test hook: writes message rows straight into the database, which the message route cannot: one issue message whose body holds a decision block (the route refuses it, 400 DECISION_BLOCK_IN_BODY), or bulk_agent_threads, `count` one-off messages of a reader to a session, each with the session's reply, which fire the same triggers as any message. Exactly one member of {message, bulk_agent_threads} must be set. Answers {ok, id} for a message.",
	Handler:     (*server).seedMessages,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusOK, Response: testSeedMessagesAnswer{}, Request: testSeedMessagesInput{}},
})
