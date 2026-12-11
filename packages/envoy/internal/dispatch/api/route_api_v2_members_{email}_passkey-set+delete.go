package api

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/members/{email}/passkey-set", Auth: authAny, Versions: onlyV2,
		Description: "Delete an email's passkeys as an administrator and clear its passkey confirmation. " +
			"When either existed, end every browser session of the person in the same transaction. " +
			"Answers 204 even when the email holds none. Needs the person and approve scopes.",
		Handler:  s.deletePasskeys,
		Resource: "passkey-set", Kind: kindSingleton,
		Scope: scopeDeployment, OAuthScopes: v2SettlesScope,
		Shape: routeShape{Status: http.StatusNoContent},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, adminRequiredRefusal, databaseUnavailableRefusal,
			{Condition: apicode.MemberInputInvalid, Code: apicode.MemberInput}},
	}
})

func (s *server) deletePasskeys(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	email, err := access.PersonPrincipal(r.PathValue("email"))
	if err != nil {
		writeError(w, r, apicode.MemberInput, err.Error())
		return
	}
	if s.deps.System == nil || s.deps.System.Pool == nil {
		s.writeHandlerError(w, r, errorf(apicode.DatabaseUnavailable, "database unavailable"))
		return
	}
	ctx := r.Context()
	err = pgx.BeginFunc(ctx, s.deps.System.Pool, func(tx pgx.Tx) error {
		deleted, confirmed, err := store.DeletePasskeysTx(ctx, tx, email)
		if err != nil {
			return err
		}
		if deleted > 0 || confirmed {
			return store.RevokeSessionsIn(ctx, tx, email)
		}
		return nil
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
