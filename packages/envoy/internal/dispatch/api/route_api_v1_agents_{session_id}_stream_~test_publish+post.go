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
		// The body is the frame's own bytes, read whole and published unparsed; only
		// ?as=responder and ?as=interrupt read it, as {"responding"} (publishFrameResponderInput,
		// agent_stream.go) and as a stop answer (publishFrameInterruptInput). Naming those arms
		// would state a contract the route does not hold its other callers to, so the body is an
		// object of any shape.
		OpaqueRequest: "the frame or history page, read whole without parsing; under " +
			"?as=responder it is read as {\"responding\": bool} instead. Under ?as=interrupt, " +
			"configure the session's answer with {\"v\":1,\"outcome\":\"stopped\",\"withdrawn\":[message IDs]}, " +
			"{\"v\":1,\"outcome\":\"nothing_to_stop\"}, or {\"v\":1,\"outcome\":\"cannot_stop\",\"reason\":\"...\"}; " +
			"an empty body removes that session's interrupt answer. This only configures the Memory relay; " +
			"call the normal interrupts route to stop a turn and record any withdrawals",
		// publishAgentStreamFrame parses those bytes as JSON only under ?as=responder and a
		// nonempty ?as=interrupt, so every other call carries whatever bytes it likes, none
		// included.
		OptionalRequest: true,
	},
})
