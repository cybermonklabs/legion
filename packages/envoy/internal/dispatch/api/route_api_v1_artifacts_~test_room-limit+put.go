package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/artifacts/_test/room-limit",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightDeployment,
	Description: "Test hook: {full} true takes the whole limit on the open documents of the process the call reached, as documents in use would, and closes those that nothing uses; false gives it back. " +
		"While it is held, a page that opens a document that is not open is refused with 4503 DOC_BUSY.",
	Handler:    (*server).holdRoomLimit,
	TestHook:   true,
	WriteClass: scopeDeployment,
	Shape:      routeShape{Status: http.StatusNoContent, Request: roomLimitInput{}},
})
