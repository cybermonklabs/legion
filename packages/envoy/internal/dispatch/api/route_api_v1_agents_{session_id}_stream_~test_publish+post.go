package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/agents/{session_id}/stream/_test/publish",
	Auth:        authAny,
	Sight:       sightDeployment,
	Description: "Test hook: publish one frame, or seed an earlier page or a stop answer, on every process's in-memory agent relay.",
	Handler:     (*server).publishAgentStreamFrame,
	TestHook:    true,
	WriteClass:  scopeSession,
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Shape: routeShape{
		Status: http.StatusOK, Response: testHookOK{}, Params: publishFrameQuery{},
		OpaqueRequest: "the frame or history page, read whole without parsing; under " +
			"?as=responder it is read as {\"responding\": bool} instead. Under ?as=interrupt, " +
			"configure the session's answer with {\"v\":1,\"outcome\":\"stopped\",\"withdrawn\":[message IDs]}, " +
			"{\"v\":1,\"outcome\":\"nothing_to_stop\"}, or {\"v\":1,\"outcome\":\"cannot_stop\",\"reason\":\"...\"}; " +
			"an empty body removes that session's interrupt answer. This only configures the Memory relay; " +
			"call the normal interrupts route to stop a turn and record any withdrawals",
		OptionalRequest: true,
	},
})
