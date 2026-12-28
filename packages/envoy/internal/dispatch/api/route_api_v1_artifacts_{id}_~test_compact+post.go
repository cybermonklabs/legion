package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:       http.MethodPost,
	Pattern:      "/api/v1/artifacts/{id}/_test/compact",
	Caller:       callerRule{Kind: callerSignedIn},
	Sight:        sightPath,
	Description:  "Test hook: fold a document's stored updates regardless of age. Answers 204 if exactly one update remains, or 409 otherwise.",
	Handler:      (*server).compactDocument,
	TestHook:     true,
	NoRequestKey: true,
	WriteClass:   scopeProject,
	ID:           &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape:        routeShape{Status: http.StatusNoContent, Also: []routeAnswer{{Status: http.StatusConflict}}},
})
