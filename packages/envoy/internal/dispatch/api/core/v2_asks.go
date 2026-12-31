package core

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var (
	AskMarkAuthority = routing.AuthorityRule{
		Where: routing.AuthorityWhere{In: routing.PartQuery, Name: "include"}, Value: "mark", Scopes: routing.Scopes{model.ScopePerson},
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
	"\"\" for an ask no address names); include=thread adds its thread and include=mark (the person scope) the " +
	"caller's mark on it."

var V2AskList = routing.ListBounds{}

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
	return Errorf(apicode.IssueNotFound, "no issue %s", key)
}
