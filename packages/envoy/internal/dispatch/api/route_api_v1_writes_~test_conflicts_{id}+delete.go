package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/writes/_test/conflicts/{id}",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightDeployment,
	Description: "Test hook: disarm the conflict that POST /api/v1/writes/_test/conflicts answered id for. Answers 204, also for an id that is armed no longer.",
	Handler:     (*server).disarmWriteConflict,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	ID:          &idRoute{Reason: "a test hook's id of an armed conflict in this process, not of a stored object"},
	Shape:       routeShape{Status: http.StatusNoContent},
})
