package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/projects/{key}/access/persons/{email}", Auth: authAny, Versions: onlyV2,
		Description: "As the project owner, remove a person's email from the access list and return the list.",
		Handler:     s.writeProjectAccessPerson,
		Resource:    "persons", Kind: kindItem, Key: "{email}",
		Scope: scopeProject, ProjectOf: projectPathProject, OAuthScopes: v2SettlesScope,
		Shape:    routeShape{Status: http.StatusOK, Response: model.ProjectAccess{}},
		Refusals: projectAccessWriteRefusals(accessInputRefusal, machineApprovalPendingRefusal, bucketUnavailableRefusal, bucketValueTooLargeRefusal),
	}
})
