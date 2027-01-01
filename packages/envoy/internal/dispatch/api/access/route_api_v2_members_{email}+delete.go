package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// memberRemoval is the person as the removal of their registration left them.
type memberRemoval struct {
	Email      string  `json:"email"`
	MemberKind *string `json:"member_kind" enum:"full,restricted" description:"The kind the person holds now; null when they went with the registration, since no sign-in ever stamped them."`
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/members/{email}", Caller: core.CallerRule{Kind: core.CallerAdminApproveForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI,
		Description: "Remove an administrator's registration of the person {email} (PUT /api/v2/members/{email}), as an " +
			"administrator (DISPATCH_ADMINS) signed in as themselves; an agent credential acting for one, whatever its " +
			"project list, is 403 ADMIN_REQUIRED, as is any other caller. Afterwards the email's kind is the kind a " +
			"sign-in gives a person with no registration: restricted for an address outside the Workspace under Google " +
			"sign-in with a domain, full for every other address. So an outside person whom no access list invites is " +
			"refused at their next sign-in, and their sessions end at the next hourly check. A person no sign-in ever " +
			"stamped goes with the registration, and the answer's member_kind is null; a person who signed in stays, so " +
			"what they wrote keeps its author. An email with no registration is 404 MEMBER_NOT_FOUND, and an email that " +
			"names nobody 400 MEMBER_INPUT. A removal that would leave a person who is no full member owning a project " +
			"or an access group is 409 MEMBER_OWNS, naming each such project the administrator sees, and changes " +
			"nothing. A removal that would leave a restricted member is refused 409 RESTRICTED_MEMBER_UNAVAILABLE in " +
			"this release, before it takes any lock or changes the person. Answers the person as the removal left them.",
		Handler:     (&Server{Server: s}).deleteMember,
		GoingExempt: core.GoingWriteProjectAccess,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: memberRemoval{}},
		Scope:       core.ScopeDeploymentForAPI,
		Resource:    "members", Kind: core.KindItemForAPI, Key: "{email}",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, adminRequiredRefusal, memberInputRefusal, memberUnknownRefusal, memberOwnsRefusal,
			restrictedMemberRefusal,
		},
		RefusalForm: core.RefusalProblem,
	}
})
