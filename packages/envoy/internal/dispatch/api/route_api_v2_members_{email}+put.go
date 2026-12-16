package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/members/{email}", Auth: authAny,
		Sight: sightOpenOnly,
		Description: "Make the person {email} a full or a restricted member, as an administrator (DISPATCH_ADMINS) signed in " +
			"as themselves; an agent credential acting for one, whatever its project list, is 403 ADMIN_REQUIRED, as is any " +
			"other caller. A restricted member sees only the projects whose lists name them. An " +
			"email nobody has signed in with is 404 MEMBER_NOT_FOUND, an email that names nobody or another kind 400 " +
			"MEMBER_INPUT, and a person who owns a project or an access group is not made restricted: 409 MEMBER_OWNS, " +
			"naming each such project the administrator sees. Answers the person as the write left them.",
		Handler:     s.putMember,
		Body:        requestBody{Kind: bodyJSON, Type: memberInput{}},
		Shape:       routeShape{Status: http.StatusOK, Response: model.Member{}},
		Scope:       scopeDeployment,
		OAuthScopes: v2SettlesScope,
		Resource:    "members", Kind: kindItem, Key: "{email}",
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, adminRequiredRefusal, memberInputRefusal, memberUnknownRefusal, memberOwnsRefusal,
		},
	}
})
