package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/projects/{key}/access/people/{email}",
	Auth:        authAny,
	Description: "As the project owner, remove a person's email from the access list and return the list.",
	Handler:     (*server).writeProjectAccessPerson,
	Successor:   successorIs(http.MethodDelete, "/projects/{key}/access/persons/{email}"),
	WriteClass:  scopeProject,
	OAuthScopes: routeScopeSet{model.ScopePerson, model.ScopeApprove},
	Shape:       routeShape{Status: http.StatusOK, Response: model.ProjectAccess{}},
})
