package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/_test/faults/{point}",
	Auth:        authAny,
	Description: "Test hook: on the process the call lands on, make the read a point names fail until the point is cleared, so its route answers its own error: event-head (the event log's head GET /auth/whoami answers) or search-results (the search routes' results read).",
	Handler:     (*server).setFault,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusNoContent},
})
