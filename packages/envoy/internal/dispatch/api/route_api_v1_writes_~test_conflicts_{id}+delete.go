package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/writes/_test/conflicts/{id}",
	Auth:        authAny,
	Sight:       sightDeployment,
	Description: "Test hook: clear this process's armed write-conflict case. An unknown case is already clear.",
	Handler:     (*server).clearWriteConflict,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	ID:          &idRoute{Reason: "A process-local fault-case ID, not a stored object; no prefix is resolved."},
	Shape:       routeShape{Status: http.StatusNoContent},
})
