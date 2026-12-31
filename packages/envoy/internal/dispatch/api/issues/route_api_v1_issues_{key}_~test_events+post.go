//go:build testhooks

package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/issues/{key}/_test/events",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: "Test hook: {type, payload} appends an artifact.removed or artifact.restored event to the issue " +
		"as the caller, using an empty artifact when payload is absent, and answers the event 201. An unknown issue is " +
		"404 ISSUE_NOT_FOUND; a missing or unsupported type is 400 INVALID_BODY.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).appendTestEvent(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: routing.ScopeDeployment,
	Shape:      core.RouteShape{Status: http.StatusCreated, Response: model.Event{}, Request: testEventInput{}},
})
