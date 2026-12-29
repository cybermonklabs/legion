package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/database/_test/forget",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightDeployment,
	Description: "Test hook: every process forgets the answers it kept from the database, keyed by its ids and counts, and keeps its pools.",
	Handler:     (*server).forgetDatabase,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusOK, Response: testHookOK{}},
})
