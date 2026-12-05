package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/projects/{key}/access/people/{email}",
	Caller:      callerRule{Kind: callerPersonApprove},
	OwnerRules:  []store.OwnerRule{store.OwnerPrivateBucket, store.OwnerReachedProjects, store.OwnerSessionProject},
	Description: "As the project owner, add a person's email to the access list and return the list.",
	Handler:     (*server).writeProjectAccessPerson,
	Successor:   successorIs(http.MethodPut, "/projects/{key}/access/persons/{email}"),
	WriteClass:  scopeProject,
	Shape:       routeShape{Status: http.StatusOK, Response: model.ProjectAccess{}},
})
