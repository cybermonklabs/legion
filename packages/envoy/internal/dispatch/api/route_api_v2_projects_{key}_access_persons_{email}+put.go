package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerManagesProjectAccess},
		Method:     http.MethodPut, Pattern: "/projects/{key}/access/persons/{email}", Auth: authAny,
		Sight: sightPath, AdminsReach: true,
		Description: "Name the person {email} on the project's list, as its owner or an administrator (DISPATCH_ADMINS), " +
			"each a full member; an administrator's agent credential writes only a project its own list names. The person " +
			"sees the project from then on, a restricted member included, once they have signed in. A person the list " +
			"names already stays as they were. An email that names nobody is 400 PROJECT_ACCESS_INPUT, and a list of 500 " +
			"already is 409 ACCESS_LIST_FULL. Appends project.access_changed naming the caller, and answers the project's access.",
		Handler:     s.putProjectAccessPerson,
		Shape:       routeShape{Status: http.StatusOK, Response: model.ProjectAccess{}},
		Scope:       scopeProject,
		ProjectOf:   projectPathProject,
		OAuthScopes: v2SettlesScope,
		Resource:    "persons", Kind: kindItem, Key: "{email}",
		Refusals: projectAccessWriteRefusals(accessListFullRefusal),
	}
})
