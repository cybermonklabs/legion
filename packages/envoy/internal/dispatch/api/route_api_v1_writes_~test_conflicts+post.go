package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/writes/_test/conflicts",
	Auth:        authAny,
	Sight:       sightDeployment,
	Description: "Test hook: arm this process's serialization failure or deadlock for an exact write method and path, at the specified transaction and statement boundary.",
	Handler:     (*server).armWriteConflict,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape: routeShape{
		Status:   http.StatusCreated,
		Request:  writeConflictInput{},
		Response: writeConflictArmed{},
	},
})
