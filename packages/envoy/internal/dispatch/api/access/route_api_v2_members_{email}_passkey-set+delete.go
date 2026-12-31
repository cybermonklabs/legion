package access

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/members/{email}/passkey-set", Caller: core.CallerRule{Kind: core.CallerAdminApproveForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI,
		Description: "Delete an email's passkeys as an administrator and clear its passkey confirmation. " +
			"When either existed, end every browser session of the person in the same transaction. " +
			"This does not revoke an unused enrollment link. " +
			"Answers 204 even when the email holds none. Needs the person and approve scopes.",
		Handler:  (&Server{Server: s}).deletePasskeys,
		Resource: "passkey-set", Kind: core.KindSingletonForAPI,
		Scope: core.ScopeDeploymentForAPI,
		Shape: core.RouteShape{Status: http.StatusNoContent},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, adminRequiredRefusal, passkeyDatabaseRefusal,
			{Condition: apicode.MemberInputInvalid, Code: apicode.MemberInput}},
	}
})

func (s *Server) deletePasskeys(w http.ResponseWriter, r *http.Request) {
	email, err := access.PersonPrincipal(r.PathValue("email"))
	if err != nil {
		core.WriteError(w, r, apicode.MemberInput, err.Error())
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := store.DeletePasskeysTx(ctx, tx, email)
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Deps.IdentityCache.ForgetLogin(email)
	w.WriteHeader(http.StatusNoContent)
}
