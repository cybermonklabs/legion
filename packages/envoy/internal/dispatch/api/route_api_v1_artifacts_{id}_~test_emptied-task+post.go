package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	OwnerRules:  []store.OwnerRule{store.OwnerMaintainsDocumentWork},
	Method:      http.MethodPost,
	Pattern:     "/api/v1/artifacts/{id}/_test/emptied-task",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	Description: "Test hook: append, with no editor, a task item whose first paragraph is empty and that holds a list, a task B under it, as a document already stored holds one, so the emptied-task browser test opens such a document.",
	Handler:     (*server).injectArtifactEmptiedTask,
	TestHook:    true,
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape:       routeShape{Status: http.StatusNoContent},
})
