package core

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var (
	AskMarkAuthority = AuthorityRuleForAPI{
		Where: AuthorityWhereForAPI{In: PartQueryForAPI, Name: "include"}, Value: "mark", Scopes: RouteScopeSet{model.ScopePerson},
	}
)

var (
	AskInvalidRefusal = apicode.Refusal{Condition: apicode.AskInvalid, Code: apicode.InvalidAsk}
)

func AskOpenRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(anchorRefusals([]apicode.Refusal{
		UndeclaredKeyRefusal, OwnerBusyRefusal, ValuePastBoundRefusal, anchorInvalidRefusal, ArtifactNotDocumentRefusal,
		AskInvalidRefusal, AssigneeNotSignedInRefusal, retiredDocumentWrittenRefusal,
		{Condition: apicode.AskKindRefused, Code: apicode.AskKindInput},
	}...), more...)
}

const AskRowText = "The ask's own fields at top level, ref (its dispatch:// address, " +
	"\"\" for an ask no address names). priority is the issue's own, and resolved_priority the one it resolves to: " +
	"its own, else that of the nearest issue above it that has one, whose key priority_from is; it is null where the " +
	"priority is the issue's own or none, and where the caller does not read that issue; all three are null for an ask " +
	"on a project document. include=thread adds its thread and include=mark (the person scope) the " +
	"caller's mark on it."

var V2AskList = ListBoundsForAPI{}

func (s *Server) RequireIssueV2(w http.ResponseWriter, r *http.Request, key string) bool {
	err := pgx.ErrNoRows
	if !access.HidesIssue(r.Context(), key) {
		err = s.RefuseMissingIssueOnPool(r.Context(), key)
	}
	if err != nil {
		s.WriteHandlerError(w, r, IssueNotFoundOf(err, key))
		return false
	}
	return true
}

func IssueHeld(ctx context.Context, q Queryer, key string) (bool, error) {
	if access.HidesIssue(ctx, key) {
		return false, nil
	}
	err := RefuseMissingIssue(ctx, q, key)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func IssueNotFoundV2(key string) error {
	return Errorf(apicode.IssueNotFound, contracts.NoIssue+"%s", key)
}
