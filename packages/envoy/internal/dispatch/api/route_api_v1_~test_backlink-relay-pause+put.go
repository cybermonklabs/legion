package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/_test/backlink-relay-pause",
	Auth:        authAny,
	Sight:       sightDeployment,
	Description: "Test hook: {held: true} holds this process's backlink count relay at the scan after its next LISTEN, once the LISTEN has committed and before the scan reads which subscribed issues' counts moved; 204 once the relay stands there, 409 PAUSE_ARMED while a hold is armed already. {held: false} lets the held scan go on; 204 whether or not one was held.",
	Handler:     (*server).pauseBacklinkRelay,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusNoContent, Request: backlinkRelayPauseInput{}},
})
