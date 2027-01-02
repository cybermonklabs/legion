package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/members/{email}", Caller: routing.Caller{Kind: routing.CallerAdminApprove}, Versions: routing.OnlyV2,
		Sight:      routing.SightOpenOnly,
		OwnerRules: []ownerrule.Rule{store.OwnerRecordsReachedProjects},
		Description: "Make the person {email} a full or a restricted member, as an administrator (DISPATCH_ADMINS) signed in " +
			"as themselves; an agent credential acting for one, whatever its project list, is 403 ADMIN_REQUIRED, as is any " +
			"other caller. A restricted member sees only the projects whose lists name them. member_kind restricted is " +
			"refused 409 RESTRICTED_MEMBER_UNAVAILABLE in this release, before the write takes any lock or changes the " +
			"person: a later release makes a restricted member, and from then a person who owns a project or an access " +
			"group is not made restricted: 409 MEMBER_OWNS, naming each such project the administrator sees. An email " +
			"nobody has signed in with is 404 MEMBER_NOT_FOUND, and an email that names nobody or another kind 400 " +
			"MEMBER_INPUT. Answers the person as the write left them.",
		Handler:  (&Server{Server: s}).putMember,
		Body:     routing.RequestBody{Kind: routing.BodyJSON, Type: memberInput{}},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: model.Member{}},
		Scope:    routing.ScopeDeployment,
		Resource: "members", Kind: routing.KindItem, Key: "{email}",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, adminRequiredRefusal, memberInputRefusal, memberUnknownRefusal, memberOwnsRefusal,
			restrictedMemberRefusal,
		},
		Going:       goingapi.Declared{Own: goingapi.OwnAccess, Row: "Set the membership of", Words: map[string]string{"member_kind": "membership"}, Example: "make sam@example.com a full member"},
		RefusalForm: routing.RefusalProblem,
	}
})
