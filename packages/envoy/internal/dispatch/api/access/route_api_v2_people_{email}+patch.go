package access

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPatch, Pattern: "/people/{email}", Caller: core.CallerRule{Kind: core.CallerAdminApproveForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI,
		Description: "Change the person {email} as an administrator. " +
			"passkeys null deletes the email's passkeys and clears its passkey confirmation; when either existed, every " +
			"browser session of the person ends in the same transaction, and logins_ended is true. Unused enrollment links " +
			"stay, and an email that holds no passkey answers the same. A body without passkeys null is 400 INVALID_INPUT. " +
			"Needs the person and approve scopes.",
		Handler:  (&Server{Server: s}).patchPerson,
		Resource: "people", Kind: core.KindItemForAPI, Key: "{email}",
		Scope: core.ScopeDeploymentForAPI,
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: PatchPersonInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: patchedPerson{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, adminRequiredRefusal, passkeyDatabaseRefusal,
			core.ValueInvalidRefusal},
	}
})

var passkeyDatabaseRefusal = apicode.Refusal{Condition: apicode.PasskeyDatabaseUnavailable, Code: apicode.DatabaseUnavailable}

// PatchPersonInput is a change of the person {email}.
type PatchPersonInput struct {
	// Passkeys is null alone (openapi_tables.go, rawFieldSchemas); a missing field leaves it nil.
	Passkeys json.RawMessage `json:"passkeys"`
}

// endsPasskeys refuses a body that does not name passkeys null.
func (body PatchPersonInput) endsPasskeys() error {
	if len(body.Passkeys) == 0 {
		return errors.New("a patch of a person names passkeys null")
	}
	if !bytes.Equal(bytes.TrimSpace(body.Passkeys), []byte("null")) {
		return errors.New("passkeys takes null alone, which deletes the email's passkeys")
	}
	return nil
}

type patchedPerson struct {
	Email       string `json:"email" description:"The person's canonical email."`
	LoginsEnded bool   `json:"logins_ended" description:"Whether the change ended every browser session of the person."`
}

func (s *Server) patchPerson(w http.ResponseWriter, r *http.Request) {
	email, err := access.PersonPrincipal(r.PathValue("email"))
	if err != nil {
		core.WriteError(w, r, apicode.InvalidInput, err.Error())
		return
	}
	if err := core.V2Body[PatchPersonInput](r).endsPasskeys(); err != nil {
		core.WriteError(w, r, apicode.InvalidInput, err.Error())
		return
	}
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
