package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/database/_test/release",
	Auth:        authAny,
	Description: "Test hook: this process uses its database again after the hold hook, and forgets the answers it kept by the database's ids and counts.",
	Handler:     (*server).releaseDatabase,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusOK, Response: testHookOK{}},
})
