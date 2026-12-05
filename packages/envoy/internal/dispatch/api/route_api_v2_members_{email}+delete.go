package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/members/{email}", Auth: authAny,
		Description: "Remove the registration of an email as an administrator: the registration no longer invites the email to sign in from outside the Workspace. A person who has signed in keeps their row and what they wrote, and takes the member kind a sign-in gives with no registration: limited for an address outside the Workspace under Google sign-in with a domain, full otherwise. A registration no sign-in stamped is deleted. Answers 204, or 404 MEMBER_NOT_REGISTERED when no registration stands. Refuse 409 MEMBER_OWNS if the removal would leave a person who is no full member owning a project or an access group.",
		Handler:     s.deleteMember,
		Resource:    "members", Kind: kindItem, Key: "{email}",
		Scope: scopeDeployment, OAuthScopes: v2SettlesScope,
		Shape: routeShape{Status: http.StatusNoContent, Refusals: []routeAnswer{{Status: http.StatusConflict, Body: memberOwnsBody{}}}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, adminRequiredRefusal, databaseUnavailableRefusal,
			bucketUnavailableRefusal, bucketValueTooLargeRefusal,
			{Condition: apicode.MemberInputInvalid, Code: apicode.MemberInput},
			{Condition: apicode.MemberStillOwns, Code: apicode.MemberOwns},
			{Condition: apicode.RegistrationMissing, Code: apicode.MemberNotRegistered}},
	}
})
