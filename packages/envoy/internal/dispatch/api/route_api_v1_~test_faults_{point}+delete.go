package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/_test/faults/{point}",
	Auth:        authAny,
	Description: "Test hook: on the process the call lands on, clear a fault point (event-head, search-results), so the read it names answers again.",
	Handler:     (*server).clearFault,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusNoContent},
})
