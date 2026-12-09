package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/projects/{key}/access/groups/{name}", Auth: authAny,
		Description: "As the project owner, remove a group from the access list and return the list.",
		Handler:     s.writeProjectAccessGroup,
		Resource:    "groups", Kind: kindItem, Key: "{name}",
		Scope: scopeProject, ProjectOf: projectPathProject, OAuthScopes: v2SettlesScope,
		Shape:    routeShape{Status: http.StatusOK, Response: model.ProjectAccess{}},
		Refusals: projectAccessWriteRefusals(accessInputRefusal, machineApprovalPendingRefusal, bucketUnavailableRefusal, bucketValueTooLargeRefusal),
	}
})
