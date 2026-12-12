package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/access-groups/{name}", Auth: authAny,
		Description: routeDescriptionNumbers.Sprintf("Create an access group or replace its members as its owner. "+
			"Set owner to transfer an existing group to another full member who has signed in. "+
			"Limited members get 403 FULL_MEMBER_REQUIRED. "+
			"A create or ownership transfer beyond %d groups per owner is 400 CAP_EXCEEDED. "+
			"More than %d distinct members is 409 GROUP_FULL. "+
			"A removal blocked by a person's machine-login approval lock is 409 MACHINE_LOGIN_APPROVAL_IN_FLIGHT and writes nothing.",
			model.MaxGroupsPerOwner, access.MaxGroupMembers),
		Handler:  s.writeAccessGroup,
		Resource: "access-groups", Kind: kindItem, Key: "{name}",
		Scope: scopeDeployment, OAuthScopes: v2SettlesScope,
		Body:  requestBody{Kind: bodyJSON, Type: accessGroupInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: model.AccessGroup{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, fullMemberRefusal, accessGroupOwnerRefusal, accessInputRefusal,
			databaseUnavailableRefusal, valuePastBoundRefusal, machineApprovalPendingRefusal,
			bucketUnavailableRefusal, bucketValueTooLargeRefusal,
			{Condition: apicode.AccessGroupAtCapacity, Code: apicode.GroupFull},
			{Condition: apicode.AccessOwnerNotAllowed, Code: apicode.OwnerNotAllowed}},
	}
})
