package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/database/_test/hold",
	Auth:        authAny,
	Description: "Test hook: this process stops using its database until the release hook or 30 s: no connection dials, and every pool closes its connections.",
	Handler:     (*server).holdDatabase,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusOK, Response: testHookOK{}},
})
