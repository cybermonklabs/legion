package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPatch, Pattern: "/people/{email}", Caller: core.CallerRule{Kind: core.CallerAdminApproveForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI,
		Description: "Say what the person {email} may see, as an administrator (DISPATCH_ADMINS) signed in as themselves; an " +
			"agent credential acting for one, whatever its project list, is 403 ADMIN_REQUIRED, as is any other caller. " +
			"member_kind full or restricted is required. restricted is refused 409 RESTRICTED_MEMBER_UNAVAILABLE in this " +
			"release, before the write takes any lock or changes the person. From the release that takes it, a person who " +
			"owns a project or an access group is not made restricted: 409 MEMBER_OWNS, naming each such project the " +
			"administrator sees. An email nobody has signed in with is 404 MEMBER_NOT_FOUND, and an email that names " +
			"nobody, another kind and a body that names anything beside member_kind are 400 MEMBER_INPUT. Answers the person as the write left them, in the form of " +
			"GET /api/v2/people for an administrator.",
		Handler:     (&Server{Server: s}).patchPersonV2,
		GoingExempt: GoingWriteProjectAccess,
		Body:        core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: memberInput{}},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: personV2{}},
		Scope:       core.ScopeDeploymentForAPI,
		Resource:    "people", Kind: core.KindItemForAPI, Key: "{email}",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, adminRequiredRefusal, memberInputRefusal, memberUnknownRefusal, memberOwnsRefusal,
			restrictedMemberRefusal,
		},
		RefusalForm: core.RefusalProblem,
	}
})
