package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/_test/backlink-hold",
	Auth:        authAny,
	Sight:       sightDeployment,
	Description: "Test hook: {issues} frees those issue keys from the hold this process's backlink count fill, mark loop and sweep skip (POST of the same path, DISPATCH_TEST_BACKLINK_HOLD_ISSUES), and no body frees every key; its fill and mark loop count the freed issues at their next pass. 204 whether or not any were held.",
	Handler:     (*server).releaseBacklinkHold,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusNoContent, Request: backlinkHoldInput{}, OptionalRequest: true},
})
