package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// personPatchInput is the body of PATCH /api/v2/people/{email}: the kind an administrator registers
// the person as, or null, which removes their registration.
type personPatchInput struct {
	MemberKind *string `json:"member_kind" enum:"full,restricted" required:"true" description:"full: sees every public project and each private one whose list names them. restricted: sees only the projects whose lists name them; refused 409 RESTRICTED_MEMBER_UNAVAILABLE in this release. null: removes the administrator's registration of the person."`
}

// personRegistration is the person as PATCH /api/v2/people/{email} left them.
type personRegistration struct {
	Email       string  `json:"email"`
	MemberKind  *string `json:"member_kind" enum:"full,restricted" description:"The kind the person holds now; null when they went with the registration, since no sign-in ever stamped them."`
	LoginsEnded bool    `json:"logins_ended" description:"Whether the write ended every login of the person: true for the removal of an outside person's full registration, false otherwise."`
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPatch, Pattern: "/people/{email}", Caller: core.CallerRule{Kind: core.CallerAdminApproveForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI,
		Description: "Register the person {email} as a full or a restricted member (member_kind full or restricted), or " +
			"remove an administrator's registration of them (member_kind null), as an administrator (DISPATCH_ADMINS) " +
			"signed in as themselves; an agent credential acting for one, whatever its project list, is 403 ADMIN_REQUIRED, " +
			"as is any other caller. A body that names no member_kind, an unknown kind and an email that names nobody are " +
			"400 MEMBER_INPUT. A restricted member sees only the projects whose lists name them. Each registration records " +
			"the kind, also when the person is that kind already or has signed in already, and an email nobody has signed " +
			"in with gets its member, which the person's first sign-in takes. A registration invites its email to sign in " +
			"with Google from outside the Workspace, and stands until a write with member_kind null removes it. " +
			"member_kind restricted is refused 409 RESTRICTED_MEMBER_UNAVAILABLE in this release, before the write takes " +
			"any lock or changes the person: a later release makes a restricted member, and from then a person who owns a " +
			"project or an access group is not made restricted: 409 MEMBER_OWNS, naming each such project the " +
			"administrator sees. Where {email} is an address outside the Workspace under Google sign-in with a domain and " +
			"the registration a removal takes is a full member's, every login of the person ends: each browser session, " +
			"each personal token and their agents' machine logins, and each unused passkey link is withdrawn. They stay a " +
			"full member who signs in no more: they become no restricted member, an invited sign-in of theirs is refused, " +
			"and only a new registration lets them in again; logins_ended is true. Such a removal while they own a project " +
			"or an access group is 409 MEMBER_OWNS, naming each such project the administrator sees, and changes nothing. " +
			"Every other removal ends no login, and leaves the kind a sign-in gives a person with no registration: " +
			"restricted for an address outside the Workspace under Google sign-in with a domain, full for every other " +
			"address. A person no sign-in ever stamped goes with the registration, and the answer's member_kind is null; a " +
			"person who signed in stays, so what they wrote keeps its author. A removal that would leave a person who is no " +
			"member owning a project or an access group is 409 MEMBER_OWNS, and changes nothing. A removal of an email with " +
			"no registration is 404 MEMBER_NOT_FOUND. Answers the person as the write left them; logins_ended is false for " +
			"every registration.",
		Handler:     (&Server{Server: s}).patchPerson,
		GoingExempt: GoingWriteProjectAccess,
		Body:        core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: personPatchInput{}},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: personRegistration{}},
		Scope:       core.ScopeDeploymentForAPI,
		OwnerRules:  []store.OwnerRule{store.OwnerEndsARegistrationsLogins},
		Resource:    "people", Kind: core.KindItemForAPI, Key: "{email}",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, adminRequiredRefusal, memberInputRefusal, memberUnknownRefusal, memberOwnsRefusal,
			restrictedMemberRefusal,
		},
		RefusalForm: core.RefusalProblem,
	}
})
