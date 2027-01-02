package core

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var (
	AskInvalidRefusal = apicode.Refusal{Condition: apicode.AskInvalid, Code: apicode.InvalidAsk}
)

func (s *Server) RequireIssueV2(w http.ResponseWriter, r *http.Request, key string) bool {
	if err := s.RefuseAbsentIssue(r.Context(), key); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}

// RefuseAbsentIssue is the 404 of an issue that does not exist or that the caller of ctx does not see.
func (s *Server) RefuseAbsentIssue(ctx context.Context, key string) error {
	err := pgx.ErrNoRows
	if !access.HidesIssue(ctx, key) {
		err = s.RefuseMissingIssueOnPool(ctx, key)
	}
	if err != nil {
		return IssueNotFoundOf(err, key)
	}
	return nil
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
