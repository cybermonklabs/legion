package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPatch,
	Pattern:     "/api/v1/projects/{key}/access",
	Auth:        authAny,
	Description: "Change a visible project's access as its owner. Set {owner} to a full member who has signed in, or set {visibility} to public. Until the private-project switch ships, private is 409 PRIVATE_PROJECTS_OFF.",
	Handler:     (*server).patchProjectAccess,
	Successor:   successorIs(http.MethodPut, "/projects/{key}/access"),
	WriteClass:  scopeProject,
	OAuthScopes: routeScopeSet{model.ScopePerson, model.ScopeApprove},
	Shape:       routeShape{Status: http.StatusOK, Request: projectAccessInput{}, Response: model.ProjectAccess{}},
})
