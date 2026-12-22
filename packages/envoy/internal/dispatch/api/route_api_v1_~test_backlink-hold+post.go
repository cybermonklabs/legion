package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/_test/backlink-hold",
	Auth:        authAny,
	Sight:       sightDeployment,
	Description: "Test hook: {issues} adds the issue keys to the hold this process's backlink count fill, mark loop and sweep skip, beside the keys it holds already, a key that names no issue yet included; a held issue keeps its marks and no other issue's count waits on it. 204. DELETE of the same path frees them.",
	Handler:     (*server).holdBacklinkIssues,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusNoContent, Request: backlinkHoldInput{}},
})
