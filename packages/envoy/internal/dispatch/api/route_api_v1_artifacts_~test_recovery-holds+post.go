package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/artifacts/_test/recovery-holds",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightDeployment,
	Description: "Test hook: {artifact_id, delay_ms} has the document's room, the next time it fails on this process, come back only after delay_ms. " +
		"delay_ms: 0 disarms it and ends a hold that runs. Answers 204.",
	Handler:    (*server).holdRoomRecovery,
	TestHook:   true,
	WriteClass: scopeDeployment,
	Shape:      routeShape{Status: http.StatusNoContent, Request: roomRecoveryHoldInput{}},
})
