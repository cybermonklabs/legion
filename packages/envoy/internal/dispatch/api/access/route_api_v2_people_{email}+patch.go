package access

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPatch, Pattern: "/people/{email}", Caller: core.CallerRule{Kind: core.CallerAdminApproveForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI,
		Description: "Change the person {email} as an administrator (DISPATCH_ADMINS), one change in each request. " +
			"registration {member_kind} registers the person as a full or a restricted member; a restricted member sees " +
			"only the projects whose lists name them. Each registration records the kind, also when the person is that " +
			"kind already or has signed in already, and an email nobody has signed in with gets its member, which the " +
			"person's first sign-in takes. A registration invites its email to sign in with Google from outside the " +
			"Workspace, and stands until registration null removes it. member_kind restricted is refused 409 " +
			"RESTRICTED_MEMBER_UNAVAILABLE in this release, before the write takes any lock or changes the person: a later " +
			"release makes a restricted member, and from then a person who owns a project or an access group is not made " +
			"restricted: 409 MEMBER_OWNS, naming each such project the administrator sees. The answer names the kind the " +
			"person holds now, and logins_ended is false. " +
			"registration null removes an administrator's registration of the person. Where {email} is an address " +
			"outside the Workspace under Google sign-in with a domain and the registration is a full member's, every login " +
			"of the person ends: each browser session, each personal token and their agents' machine logins, and each " +
			"unused passkey link is withdrawn. They stay a full member who signs in no more: they become no restricted " +
			"member, an invited sign-in of theirs is refused, and only a new registration lets them in again; logins_ended " +
			"is true. Such a removal while they own a project or an access group is 409 MEMBER_OWNS, naming each such " +
			"project the administrator sees, and changes nothing. Every other removal ends no login, and leaves the kind a " +
			"sign-in gives a person with no registration: restricted for an address outside the Workspace under Google " +
			"sign-in with a domain, full for every other address. A person no sign-in ever stamped goes with the " +
			"registration, and the answer names no member_kind; a person who signed in stays, so what they wrote keeps its " +
			"author, and the answer names their kind. A removal that would leave a person who is no member owning a " +
			"project or an access group is 409 MEMBER_OWNS, and changes nothing. A removal of an email with no " +
			"registration is 404 MEMBER_NOT_FOUND. " +
			"passkeys null deletes the email's passkeys and clears its passkey confirmation; when either existed, every " +
			"browser session of the person ends in the same transaction, and logins_ended is true. Unused enrollment links " +
			"stay, and an email that holds no passkey answers the same. " +
			"passkey_link {} makes the email's single-use passkey enrollment link. The email must be invited: a project's " +
			"access list names it, directly or through a group, or an admin registered it; owning a project invites " +
			"nobody, and a Workspace address signs in through Google alone. Enrollment links are not yet available in this " +
			"release. The link uses the canonical address, lasts seven days and ends the email's unused links. Its token " +
			"is stored only as a hash. The answer names the email, whether its sessions ended, and the link where one " +
			"was made. It is shown once. An Idempotency-Key keeps no answer of this route: a repeat of any change is 409 " +
			"KEY_COMMITTED, with no link. A body that names no change, or more than one, is 400 MEMBER_INPUT, as are a " +
			"registration with no known member_kind and an email that names nobody. Needs the person and approve scopes; " +
			"an agent credential acting for an administrator, whatever its project list, is 403 ADMIN_REQUIRED, as is any " +
			"other caller, and a box sign-in cannot make a credential, so this route refuses it.",
		Handler:     (&Server{Server: s}).patchPerson,
		GoingExempt: GoingWriteProjectAccess,
		Resource:    "people", Kind: core.KindItemForAPI, Key: "{email}",
		Scope:             core.ScopeDeploymentForAPI,
		OwnerRules:        []store.OwnerRule{store.OwnerEndsARegistrationsLogins},
		CreatesCredential: true, AnswerHoldsSecret: true,
		// A link asked for while links are not yet available writes nothing, so it keeps no request key
		// and binds no invocation.
		KeyedFor: func(r *http.Request) (core.KeyedRoute, bool) {
			asksLink := core.V2Body[PatchPersonInput](r).PasskeyLink != nil
			return core.KeyedRoute{Unkeyed: true, WritesNothing: true}, asksLink && !s.Deps.PasskeyLinksAvailable
		},
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: PatchPersonInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: patchedPerson{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, adminRequiredRefusal, passkeyDatabaseRefusal, memberInputRefusal,
			memberUnknownRefusal, memberOwnsRefusal,
			{Condition: apicode.PasskeyEmailNotInvited, Code: apicode.PasskeyLinkNotInvited},
			{Condition: apicode.PasskeyEmailOnWorkspace, Code: apicode.PasskeyLinkWorkspaceEmail},
			restrictedMemberRefusal},
	}
})

var passkeyDatabaseRefusal = apicode.Refusal{Condition: apicode.PasskeyDatabaseUnavailable, Code: apicode.DatabaseUnavailable}

// PatchPersonInput is a change of the person {email}. Each field names one change, and a request
// names one of them: the writes of the changes take their locks in orders that one transaction
// cannot join.
type PatchPersonInput struct {
	// Registration is a PersonRegistrationInput or null (openapi_tables.go, rawFieldSchemas); a missing
	// field leaves it nil.
	Registration json.RawMessage `json:"registration"`
	// Passkeys is null alone (openapi_tables.go, rawFieldSchemas); a missing field leaves it nil.
	Passkeys    json.RawMessage     `json:"passkeys"`
	PasskeyLink *passkeyLinkRequest `json:"passkey_link" description:"{} alone: make a new single-use passkey enrollment link for the email and end its unused links. The answer holds the link once."`
}

// PersonRegistrationInput is the registration a patch of a person makes: the kind of member an
// administrator registers the person as.
type PersonRegistrationInput struct {
	MemberKind string `json:"member_kind" enum:"full,restricted" required:"true" description:"full: sees every public project and each private one whose list names them. restricted: sees only the projects whose lists name them; refused 409 RESTRICTED_MEMBER_UNAVAILABLE in this release."`
}

type passkeyLinkRequest struct{}

// personChange is the one change a patch of a person names.
type personChange int

const (
	registersMember personChange = iota
	removesRegistration
	deletesPasskeys
	makesPasskeyLink
)

// change answers the one change body names, and the member kind a registration names; it refuses a
// body that names none, or more than one, or names one in a form its field does not take.
func (body PatchPersonInput) change() (personChange, string, error) {
	var named []personChange
	var kind string
	if len(body.Registration) > 0 {
		if isJSONNull(body.Registration) {
			named = append(named, removesRegistration)
		} else {
			var registration PersonRegistrationInput
			decoder := json.NewDecoder(bytes.NewReader(body.Registration))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&registration); err != nil || registration.MemberKind == "" {
				return 0, "", errors.New(`registration takes {"member_kind": "full" or "restricted"}, or null, which removes the registration`)
			}
			named, kind = append(named, registersMember), registration.MemberKind
		}
	}
	if len(body.Passkeys) > 0 {
		if !isJSONNull(body.Passkeys) {
			return 0, "", errors.New("passkeys takes null alone, which deletes the email's passkeys")
		}
		named = append(named, deletesPasskeys)
	}
	if body.PasskeyLink != nil {
		named = append(named, makesPasskeyLink)
	}
	switch len(named) {
	case 0:
		return 0, "", errors.New("a patch of a person names registration, passkeys or passkey_link")
	case 1:
		return named[0], kind, nil
	}
	return 0, "", errors.New("a patch of a person names one change: send registration, passkeys and passkey_link in separate requests")
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

type patchedPerson struct {
	Email       string             `json:"email" description:"The person's canonical email."`
	MemberKind  *string            `json:"member_kind,omitempty" enum:"full,restricted" description:"Answered to a registration alone: the kind the person holds now. The removal of a registration names none where the person went with it, since no sign-in ever stamped them."`
	LoginsEnded bool               `json:"logins_ended" description:"Whether the change ended every browser session of the person. The removal of an outside person's full registration also ends each personal token and their agents' machine logins; a registration ends none."`
	PasskeyLink *passkeyLinkAnswer `json:"passkey_link,omitempty" description:"The link that passkey_link made, shown in this answer alone."`
}

type passkeyLinkAnswer struct {
	Link      string    `json:"link"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (s *Server) patchPerson(w http.ResponseWriter, r *http.Request) {
	email, err := access.PersonPrincipal(r.PathValue("email"))
	if err != nil {
		core.WriteError(w, r, apicode.MemberInput, err.Error())
		return
	}
	change, kind, err := core.V2Body[PatchPersonInput](r).change()
	if err != nil {
		core.WriteError(w, r, apicode.MemberInput, err.Error())
		return
	}
	switch change {
	case registersMember:
		if member, ok := s.setMemberKind(w, r, kind); ok {
			core.WriteJSON(w, http.StatusOK, patchedPerson{Email: member.Email, MemberKind: &member.MemberKind})
		}
	case removesRegistration:
		if answer, ok := s.removeRegistration(w, r, email); ok {
			core.WriteJSON(w, http.StatusOK, answer)
		}
	case deletesPasskeys:
		s.deletePasskeys(w, r, email)
	default:
		s.createPasskeyLink(w, r, email)
	}
}

func (s *Server) deletePasskeys(w http.ResponseWriter, r *http.Request, email string) {
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	var ended bool
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		ended, err = store.DeletePasskeysTx(ctx, tx, email)
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Deps.IdentityCache.ForgetLogin(email)
	core.WriteJSON(w, http.StatusOK, patchedPerson{Email: email, LoginsEnded: ended})
}

func (s *Server) createPasskeyLink(w http.ResponseWriter, r *http.Request, email string) {
	if s.Deps.WorkspaceAddress != nil && s.Deps.WorkspaceAddress(email) {
		core.WriteError(w, r, apicode.PasskeyLinkWorkspaceEmail, "a Workspace address signs in with Google alone")
		return
	}
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	madeBy, _ := core.ActorPerson(actor)
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	stop := core.AuthTimeOf(ctx).Span()
	invited, err := access.Invited(ctx, pool, email)
	stop()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !invited {
		core.WriteError(w, r, apicode.PasskeyLinkNotInvited, identity.ErrNotInvited.Error())
		return
	}
	if !s.Deps.PasskeyLinksAvailable {
		core.WriteError(w, r, apicode.RestrictedMemberUnavailable, "restricted member enrollment is not yet available in this release")
		return
	}
	var link passkeyLinkAnswer
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		token, hash, err := identity.NewLinkToken()
		if err != nil {
			return err
		}
		_, expiresAt, err := store.MakeLinkTx(ctx, tx, hash, email, madeBy)
		if err != nil {
			return err
		}
		stopRecheck := core.AuthTimeOf(ctx).Span()
		invited, err := access.Invited(ctx, tx, email)
		stopRecheck()
		if err != nil {
			return err
		}
		if !invited {
			return core.Errorf(apicode.PasskeyLinkNotInvited, "%s", identity.ErrNotInvited)
		}
		link = passkeyLinkAnswer{Link: s.Deps.Origins.Canonical() + "/enroll#" + token, ExpiresAt: expiresAt}
		return nil
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, patchedPerson{Email: email, PasskeyLink: &link})
}
