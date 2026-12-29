package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/writes/_test/attempts",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightDeployment,
	Description: "Test hook: the ended runs of a write's handler on this process, oldest first, for one method and one exact request path: each run's answer, what Postgres refused it, what it made durable and which document rooms it failed.",
	Handler:     (*server).readWriteAttempts,
	TestHook:    true,
	Read:        readNoHistory,
	Shape: routeShape{
		Status: http.StatusOK,
		Params: struct {
			Method string `query:"method" required:"true"`
			Path   string `query:"path" required:"true"`
		}{},
		Response: writeAttemptsAnswer{},
	},
})
