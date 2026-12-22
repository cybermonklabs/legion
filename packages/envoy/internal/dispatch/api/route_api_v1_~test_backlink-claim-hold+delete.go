package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/_test/backlink-claim-hold",
	Auth:        authAny,
	Sight:       sightDeployment,
	Description: "Test hook: let go the backlink count POST of the same path holds in this process, which then commits; 204 whether or not one was held.",
	Handler:     (*server).releaseBacklinkCount,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusNoContent},
})
