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
		Description: "Change the person {email} as an administrator, one change in each request. " +
			"passkeys null deletes the email's passkeys and clears its passkey confirmation; when either existed, every " +
			"browser session of the person ends in the same transaction, and logins_ended is true. Unused enrollment links " +
			"stay, and an email that holds no passkey answers the same. " +
			"passkey_link {} makes the email's single-use passkey enrollment link. The email must be invited: a project's " +
			"access list names it, directly or through a group, or an admin registered it; owning a project invites " +
			"nobody, and a Workspace address signs in through Google alone. Enrollment links are not yet available in this " +
			"release. The link uses the canonical address, lasts seven days and ends the email's unused links. Its token " +
			"is stored only as a hash. The answer names the email, whether its sessions ended, and the link where one " +
			"was made. It is shown once and an Idempotency-Key never keeps it: a repeat is 409 KEY_COMMITTED, with no " +
			"link. A body that names no change, or both, is 400 MEMBER_INPUT. Needs the person and approve scopes; a box " +
			"sign-in cannot make a credential, so this route refuses it.",
		Handler:  (&Server{Server: s}).patchPerson,
		Resource: "people", Kind: core.KindItemForAPI, Key: "{email}",
		Scope:             core.ScopeDeploymentForAPI,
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
			{Condition: apicode.PasskeyEmailNotInvited, Code: apicode.PasskeyLinkNotInvited},
			{Condition: apicode.PasskeyEmailOnWorkspace, Code: apicode.PasskeyLinkWorkspaceEmail},
			restrictedMemberRefusal},
	}
})

var passkeyDatabaseRefusal = apicode.Refusal{Condition: apicode.PasskeyDatabaseUnavailable, Code: apicode.DatabaseUnavailable}

// PatchPersonInput is a change of the person {email}. Each field names one change, and a request
// names one of them: the writes of the two take their locks in orders that one transaction cannot
// join.
type PatchPersonInput struct {
	// Passkeys is null alone (openapi_tables.go, rawFieldSchemas); a missing field leaves it nil.
	Passkeys    json.RawMessage     `json:"passkeys"`
	PasskeyLink *passkeyLinkRequest `json:"passkey_link" description:"{} alone: make a new single-use passkey enrollment link for the email and end its unused links. The answer holds the link once."`
}

type passkeyLinkRequest struct{}

// endsPasskeys reports whether body deletes the email's passkeys, where it names its one change,
// and refuses it otherwise.
func (body PatchPersonInput) endsPasskeys() (bool, error) {
	ends := len(body.Passkeys) > 0
	if ends && !bytes.Equal(bytes.TrimSpace(body.Passkeys), []byte("null")) {
		return false, errors.New("passkeys takes null alone, which deletes the email's passkeys")
	}
	switch {
	case ends && body.PasskeyLink != nil:
		return false, errors.New("a patch of a person names one change: send passkeys and passkey_link in separate requests")
	case !ends && body.PasskeyLink == nil:
		return false, errors.New("a patch of a person names passkeys or passkey_link")
	}
	return ends, nil
}

type patchedPerson struct {
	Email       string             `json:"email" description:"The person's canonical email."`
	LoginsEnded bool               `json:"logins_ended" description:"Whether the change ended every browser session of the person."`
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
	endsPasskeys, err := core.V2Body[PatchPersonInput](r).endsPasskeys()
	if err != nil {
		core.WriteError(w, r, apicode.MemberInput, err.Error())
		return
	}
	if endsPasskeys {
		s.deletePasskeys(w, r, email)
		return
	}
	s.createPasskeyLink(w, r, email)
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
