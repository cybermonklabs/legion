package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/projects/{key}/access/groups/{name}", Caller: callerRule{Kind: callerPersonApprove},
		OwnerRules:  []store.OwnerRule{store.OwnerPrivateBucket, store.OwnerReachedProjects, store.OwnerSessionProject},
		Description: "As the project owner, remove a group from the access list and return the list.",
		Handler:     s.writeProjectAccessGroup,
		Resource:    "groups", Kind: kindItem, Key: "{name}",
		Scope: scopeProject, ProjectOf: projectPathProject,
		Shape:    routeShape{Status: http.StatusOK, Response: model.ProjectAccess{}},
		Refusals: projectAccessWriteRefusals(accessInputRefusal, machineApprovalPendingRefusal, bucketUnavailableRefusal, bucketValueTooLargeRefusal),
	}
})
