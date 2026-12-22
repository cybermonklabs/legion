package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/writes/_test/attempts",
	Auth:        authAny,
	Sight:       sightDeployment,
	Description: "Test hook: read this process's completed write attempts for an exact method and path, ordered by their start time.",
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
