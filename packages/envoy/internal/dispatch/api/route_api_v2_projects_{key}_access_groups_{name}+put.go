package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/access/groups/{name}", Auth: authAny,
		Description: routeDescriptionNumbers.Sprintf("As the project owner, add an existing group to the access list and return the list. "+
			"A missing group is 404 GROUP_NOT_FOUND. "+
			"The access list holds at most %d people and groups. "+
			"Adding an entry beyond that bound is 409 ACCESS_LIST_FULL.", access.MaxPrincipals),
		Handler:  s.writeProjectAccessGroup,
		Resource: "groups", Kind: kindItem, Key: "{name}",
		Scope: scopeProject, ProjectOf: projectPathProject, OAuthScopes: v2SettlesScope,
		Shape:    routeShape{Status: http.StatusOK, Response: model.ProjectAccess{}},
		Refusals: projectAccessWriteRefusals(accessInputRefusal, accessGroupMissingRefusal, accessListFullRefusal, bucketUnavailableRefusal, bucketValueTooLargeRefusal),
	}
})
