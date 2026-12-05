package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/members/{email}", Caller: callerRule{Kind: callerPersonApprove},
		OwnerRules:  []store.OwnerRule{store.OwnerMemberKindChange, store.OwnerPrivateBucket, store.OwnerReachedProjects},
		Description: "Set a member's kind to full or limited as an administrator. Register the email if the person has not signed in. Refuse 409 MEMBER_OWNS if making the person limited would leave them owning a project or an access group.",
		Handler:     s.putMember,
		Resource:    "members", Kind: kindItem, Key: "{email}",
		Scope: scopeDeployment,
		Body:  requestBody{Kind: bodyJSON, Type: memberInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: model.Member{}, Refusals: []routeAnswer{{Status: http.StatusConflict, Body: memberOwnsBody{}}}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, adminRequiredRefusal, databaseUnavailableRefusal,
			bucketUnavailableRefusal, bucketValueTooLargeRefusal,
			{Condition: apicode.MemberInputInvalid, Code: apicode.MemberInput},
			{Condition: apicode.MemberStillOwns, Code: apicode.MemberOwns}},
	}
})
