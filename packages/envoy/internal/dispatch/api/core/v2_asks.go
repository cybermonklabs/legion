package core

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

var (
	AskInvalidRefusal = apicode.Refusal{Condition: apicode.AskInvalid, Code: apicode.InvalidAsk}
)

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
