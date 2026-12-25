package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/artifacts/_test/recovery-holds",
	Auth:        authAny,
	Sight:       sightDeployment,
	Description: "Test hook: hold this process's failed room eviction for artifact_id by delay_ms, from zero to the keyed handler's limit; zero clears the hold.",
	Handler:     (*server).holdRoomRecovery,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape: routeShape{
		Status:  http.StatusNoContent,
		Request: roomRecoveryHoldInput{},
	},
})
