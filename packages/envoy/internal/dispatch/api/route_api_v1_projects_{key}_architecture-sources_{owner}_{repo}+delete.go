package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/projects/{key}/architecture-sources/{owner}/{repo}",
	Caller:      callerRule{Kind: callerSignedIn},
	OwnerRules:  []store.OwnerRule{store.OwnerSessionProject},
	Description: "Remove one architecture source of a project and the components it projected; every other source's components stay.",
	Handler:     (*server).deleteArchitectureSource,
	Successor:   successorIs(http.MethodDelete, "/projects/{key}/architecture-sources/{owner}/{repo}"),
	WriteClass:  scopeProject,
	Shape: routeShape{
		Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true,
	},
})
