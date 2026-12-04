package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/projects/{key}/access/persons/{email}", Caller: callerRule{Kind: callerPersonApprove}, Versions: onlyV2,
		OwnerRules:  []store.OwnerRule{store.OwnerPrivateBucket, store.OwnerReachedProjects, store.OwnerSessionProject},
		Description: "As the project owner, remove a person's email from the access list and return the list.",
		Handler:     s.writeProjectAccessPerson,
		Resource:    "persons", Kind: kindItem, Key: "{email}",
		Scope: scopeProject, ProjectOf: projectPathProject,
		Shape:    routeShape{Status: http.StatusOK, Response: model.ProjectAccess{}},
		Refusals: projectAccessWriteRefusals(accessInputRefusal, machineApprovalPendingRefusal, bucketUnavailableRefusal, bucketValueTooLargeRefusal),
	}
})
