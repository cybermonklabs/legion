package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	OwnerRules:  []store.OwnerRule{store.OwnerMaintainsDocumentWork},
	Method:      http.MethodPost,
	Pattern:     "/api/v1/artifacts/{id}/_test/newer-content",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	Description: "Test hook: append an element no build knows, so the document holds newer content.",
	Handler:     (*server).injectArtifactNewerContent,
	TestHook:    true,
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape:       routeShape{Status: http.StatusNoContent},
})
