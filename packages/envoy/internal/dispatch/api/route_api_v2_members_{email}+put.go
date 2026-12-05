package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/members/{email}", Auth: authAny,
		Description: "Set a member's kind to full or limited as an administrator. Every successful call records a registration that invites the email to sign in from outside the Workspace under Google sign-in with a domain, even when the person has signed in or already holds that kind. The registration stands until an administrator removes it. Refuse 409 MEMBER_OWNS if changing a full member to limited would leave them owning a project or an access group.",
		Handler:     s.putMember,
		Resource:    "members", Kind: kindItem, Key: "{email}",
		Scope: scopeDeployment, OAuthScopes: v2SettlesScope,
		Body:  requestBody{Kind: bodyJSON, Type: memberInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: model.Member{}, Refusals: []routeAnswer{{Status: http.StatusConflict, Body: memberOwnsBody{}}}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, adminRequiredRefusal, databaseUnavailableRefusal,
			bucketUnavailableRefusal, bucketValueTooLargeRefusal,
			{Condition: apicode.MemberInputInvalid, Code: apicode.MemberInput},
			{Condition: apicode.MemberStillOwns, Code: apicode.MemberOwns}},
	}
})
