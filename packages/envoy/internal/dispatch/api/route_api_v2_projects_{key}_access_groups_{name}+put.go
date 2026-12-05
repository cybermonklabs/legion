package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/access/groups/{name}", Caller: callerRule{Kind: callerPersonApprove},
		OwnerRules:  []store.OwnerRule{store.OwnerPrivateBucket, store.OwnerReachedProjects, store.OwnerSessionProject},
		Description: "As the project owner, add an existing group to the access list and return the list. A missing group is 404 GROUP_NOT_FOUND.",
		Handler:     s.writeProjectAccessGroup,
		Resource:    "groups", Kind: kindItem, Key: "{name}",
		Scope: scopeProject, ProjectOf: projectPathProject,
		Shape:    routeShape{Status: http.StatusOK, Response: model.ProjectAccess{}},
		Refusals: projectAccessWriteRefusals(accessInputRefusal, accessGroupMissingRefusal, accessListFullRefusal, bucketUnavailableRefusal, bucketValueTooLargeRefusal),
	}
})
