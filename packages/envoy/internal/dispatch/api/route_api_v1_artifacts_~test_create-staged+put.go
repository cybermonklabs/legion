//go:build testhooks

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/artifacts/_test/create-staged",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightDeployment,
	Description: "Test hook: {on, image_links_only} makes this process create, or no longer create, each element that its block schema reads and stages for a later version, or with image_links_only the link around a picture alone. " +
		"The schema that it serves stays as it is, so no document connection closes. Answers 204; a body without on is 400 INVALID_BODY.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).setCreateStaged(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: routing.ScopeDeployment,
	Shape:      core.RouteShape{Status: http.StatusNoContent, Request: createStagedInput{}},
})
