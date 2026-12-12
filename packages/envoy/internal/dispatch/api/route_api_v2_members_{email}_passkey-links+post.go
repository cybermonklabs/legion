package api

import (
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/members/{email}/passkey-links", Auth: authAny, Versions: onlyV2,
		Description: "Make an invited email's single-use passkey enrollment link as an administrator. " +
			"An access list, a listed group or an administrator's registration must invite the email, " +
			"and a Workspace address signs in through Google alone. The link uses the canonical address, " +
			"lasts seven days and ends the email's unused links. Its token is stored only as a hash. " +
			"The answer is shown once and an Idempotency-Key never keeps it: a repeat is 409 KEY_COMMITTED, " +
			"with no link. Needs the person and approve scopes; a box sign-in cannot make a credential.",
		Handler:  s.createPasskeyLink,
		Resource: "passkey-links", Kind: kindCollection,
		Scope: scopeDeployment, OAuthScopes: v2SettlesScope,
		CreatesCredential: true, AnswerHoldsSecret: true,
		Shape: routeShape{Status: http.StatusCreated, Response: passkeyLinkAnswer{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, adminRequiredRefusal, databaseUnavailableRefusal,
			{Condition: apicode.MemberInputInvalid, Code: apicode.MemberInput},
			{Condition: apicode.PasskeyEmailNotInvited, Code: apicode.PasskeyLinkNotInvited},
			{Condition: apicode.PasskeyEmailOnWorkspace, Code: apicode.PasskeyLinkWorkspaceEmail}},
	}
})

type passkeyLinkAnswer struct {
	Link      string    `json:"link"`
	ExpiresAt time.Time `json:"expires_at"`
}

// createPasskeyLink checks deployment authority before reading invitations or making a token.
// Identity state lives on the system pool: an admin's viewer need not see an inviting project.
func (s *server) createPasskeyLink(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	email, err := access.PersonPrincipal(r.PathValue("email"))
	if err != nil {
		writeError(w, r, apicode.MemberInput, err.Error())
		return
	}
	if s.deps.WorkspaceAddress != nil && s.deps.WorkspaceAddress(email) {
		writeError(w, r, apicode.PasskeyLinkWorkspaceEmail, "a Workspace address signs in with Google alone")
		return
	}
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	madeBy, _ := actorPerson(actor)
	if s.deps.System == nil || s.deps.System.Pool == nil {
		s.writeHandlerError(w, r, errorf(apicode.DatabaseUnavailable, "database unavailable"))
		return
	}
	ctx := r.Context()
	var answer passkeyLinkAnswer
	err = pgx.BeginFunc(ctx, s.deps.System.Pool, func(tx pgx.Tx) error {
		invited, err := access.Invited(ctx, tx, email)
		if err != nil {
			return err
		}
		if !invited {
			return errorf(apicode.PasskeyLinkNotInvited, "no access list, listed group or administrator's registration invites this email")
		}
		token, hash, err := identity.NewLinkToken()
		if err != nil {
			return err
		}
		_, expiresAt, err := store.MakeLinkTx(ctx, tx, hash, email, madeBy)
		if err != nil {
			return err
		}
		answer = passkeyLinkAnswer{Link: s.deps.Origins.Canonical() + "/enroll#" + token, ExpiresAt: expiresAt}
		return nil
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, answer)
}
