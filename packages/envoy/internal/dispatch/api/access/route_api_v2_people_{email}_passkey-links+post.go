package access

import (
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const passkeyLinkPattern = "/people/{email}/passkey-links"

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: passkeyLinkPattern, Caller: core.CallerRule{Kind: core.CallerAdminApproveForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI,
		Description: "Make an invited email's single-use passkey enrollment link as an administrator. " +
			"The email must be invited: a project's access list names it, directly or through a group, or an admin registered it; " +
			"owning a project invites nobody, and a Workspace address signs in through Google alone. " +
			"Enrollment links are not yet available in this release. The link uses the canonical address, " +
			"lasts seven days and ends the email's unused links. Its token is stored only as a hash. " +
			"The answer is shown once and an Idempotency-Key never keeps it: a repeat is 409 KEY_COMMITTED, " +
			"with no link. Needs the person and approve scopes; a box sign-in cannot make a credential.",
		Handler:  (&Server{Server: s}).createPasskeyLink,
		Resource: "passkey-links", Kind: core.KindCollectionForAPI,
		Scope:             core.ScopeDeploymentForAPI,
		CreatesCredential: true, AnswerHoldsSecret: true,
		// A held link creation writes nothing, so it keeps no request key and binds no invocation.
		KeyedFor: func(*http.Request) (core.KeyedRoute, bool) {
			return core.KeyedRoute{Unkeyed: true, WritesNothing: true}, !s.Deps.PasskeyLinksAvailable
		},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: passkeyLinkAnswer{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, adminRequiredRefusal, passkeyDatabaseRefusal,
			{Condition: apicode.MemberInputInvalid, Code: apicode.MemberInput},
			{Condition: apicode.PasskeyEmailNotInvited, Code: apicode.PasskeyLinkNotInvited},
			{Condition: apicode.PasskeyEmailOnWorkspace, Code: apicode.PasskeyLinkWorkspaceEmail},
			{Condition: apicode.RestrictedMemberOff, Code: apicode.RestrictedMemberUnavailable}},
	}
})

var passkeyDatabaseRefusal = apicode.Refusal{Condition: apicode.PasskeyDatabaseUnavailable, Code: apicode.DatabaseUnavailable}

type passkeyLinkAnswer struct {
	Link      string    `json:"link"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (s *Server) createPasskeyLink(w http.ResponseWriter, r *http.Request) {
	email, err := access.PersonPrincipal(r.PathValue("email"))
	if err != nil {
		core.WriteError(w, r, apicode.MemberInput, err.Error())
		return
	}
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
	var answer passkeyLinkAnswer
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
		answer = passkeyLinkAnswer{Link: s.Deps.Origins.Canonical() + "/enroll#" + token, ExpiresAt: expiresAt}
		return nil
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusCreated, answer)
}
