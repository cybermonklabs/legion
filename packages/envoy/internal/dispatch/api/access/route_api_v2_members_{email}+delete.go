package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// memberRemoval is the person as the removal of their registration left them.
type memberRemoval struct {
	Email       string  `json:"email"`
	MemberKind  *string `json:"member_kind" enum:"full,restricted" description:"The kind the person holds now; null when they went with the registration, since no sign-in ever stamped them."`
	LoginsEnded bool    `json:"logins_ended" description:"Whether the removal ended every login of the person: true for an outside person's full registration, false otherwise."`
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/members/{email}", Caller: core.CallerRule{Kind: core.CallerAdminApproveForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI,
		Description: "Remove an administrator's registration of the person {email} (PUT /api/v2/members/{email}), as an " +
			"administrator (DISPATCH_ADMINS) signed in as themselves; an agent credential acting for one, whatever its " +
			"project list, is 403 ADMIN_REQUIRED, as is any other caller. Where {email} is an address outside the " +
			"Workspace under Google sign-in with a domain and the registration is a full member's, every login of the " +
			"person ends: each browser session, each personal token and their agents' machine logins, and each unused " +
			"passkey link is withdrawn. They stay a full member who signs in no more: they become no restricted member, " +
			"an invited sign-in of theirs is refused, and only a new registration lets them in again; logins_ended is " +
			"true. Such a removal while they own a project or an access group is 409 MEMBER_OWNS, naming each such " +
			"project the administrator sees, and changes nothing. Every other removal ends no login, and leaves the kind " +
			"a sign-in gives a person with no registration: restricted for an address outside the Workspace under Google " +
			"sign-in with a domain, full for every other address. A person no sign-in ever stamped goes with the " +
			"registration, and the answer's member_kind is null; a person who signed in stays, so what they wrote keeps " +
			"its author. A removal that would leave a person who is no member owning a project or an access group is 409 " +
			"MEMBER_OWNS, and changes nothing. An email with no registration is 404 MEMBER_NOT_FOUND, and an email that " +
			"names nobody 400 MEMBER_INPUT. Answers the person as the removal left them.",
		Handler:     (&Server{Server: s}).deleteMember,
		GoingExempt: core.GoingWriteProjectAccess,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: memberRemoval{}},
		Scope:       core.ScopeDeploymentForAPI,
		OwnerRules:  []store.OwnerRule{store.OwnerEndsARegistrationsLogins},
		Resource:    "members", Kind: core.KindItemForAPI, Key: "{email}",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, adminRequiredRefusal, memberInputRefusal, memberUnknownRefusal, memberOwnsRefusal,
		},
		RefusalForm: core.RefusalProblem,
	}
})
