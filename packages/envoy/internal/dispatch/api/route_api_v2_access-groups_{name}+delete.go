package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/access-groups/{name}", Auth: authAny,
		Description: "Delete an access group as its owner and remove it from the project access lists that name it. Limited members get 403 FULL_MEMBER_REQUIRED.",
		Handler:     s.writeAccessGroup,
		Resource:    "access-groups", Kind: kindItem, Key: "{name}",
		Scope: scopeDeployment, OAuthScopes: v2SettlesScope,
		Shape: routeShape{Status: http.StatusNoContent},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, fullMemberRefusal, accessGroupOwnerRefusal, accessGroupMissingRefusal,
			accessInputRefusal, databaseUnavailableRefusal, machineApprovalPendingRefusal,
			bucketUnavailableRefusal, bucketValueTooLargeRefusal},
	}
})
