//go:build testhooks

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/artifacts/{id}/_test/compact",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightPathForAPI,
	Description: "Test hook: fold a document's stored updates regardless of age. Answers 204 if exactly one update remains, or 409 otherwise.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).compactDocument(arg0, arg1)
	},
	TestHook:     true,
	NoRequestKey: true,
	WriteClass:   core.ScopeProjectForAPI,
	ID:           &core.IdRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape:        core.RouteShape{Status: http.StatusNoContent, Also: []core.RouteAnswer{{Status: http.StatusConflict}}},
})
