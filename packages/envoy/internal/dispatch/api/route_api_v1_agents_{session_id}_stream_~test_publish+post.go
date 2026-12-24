//go:build testhooks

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
	Description: "Test hook: publish one frame or seed an earlier page on every process's in-memory agent relay.",
	Handler:     (*server).publishAgentStreamFrame,
	TestHook:    true,
	WriteClass:  scopeSession,
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Shape: routeShape{
		Status: http.StatusOK, Response: testHookOK{}, Params: publishFrameQuery{},
		OpaqueRequest: "the frame or history page, read whole without parsing; under " +
			"?as=responder it is read as {\"responding\": bool} instead",
		OptionalRequest: true,
	},
})
