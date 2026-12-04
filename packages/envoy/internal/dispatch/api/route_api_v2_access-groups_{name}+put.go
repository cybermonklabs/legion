package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/access-groups/{name}", Caller: callerRule{Kind: callerPersonApprove},
		OwnerRules:  []store.OwnerRule{store.OwnerAccessGroupWrite, store.OwnerPrivateBucket, store.OwnerReachedProjects, store.OwnerSessionProject},
		Description: "Create an access group or replace its members as its owner. Set owner to transfer an existing group to another full member who has signed in. Limited members get 403 FULL_MEMBER_REQUIRED.",
		Handler:     s.writeAccessGroup,
		Resource:    "access-groups", Kind: kindItem, Key: "{name}",
		Scope: scopeDeployment,
		Body:  requestBody{Kind: bodyJSON, Type: accessGroupInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: model.AccessGroup{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, fullMemberRefusal, accessGroupOwnerRefusal, accessInputRefusal,
			databaseUnavailableRefusal, valuePastBoundRefusal, machineApprovalPendingRefusal,
			bucketUnavailableRefusal, bucketValueTooLargeRefusal,
			{Condition: apicode.AccessGroupAtCapacity, Code: apicode.GroupFull},
			{Condition: apicode.AccessOwnerNotAllowed, Code: apicode.OwnerNotAllowed}},
	}
})
