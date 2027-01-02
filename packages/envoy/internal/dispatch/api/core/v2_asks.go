package core

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var (
	AskInvalidRefusal = apicode.Refusal{Condition: apicode.AskInvalid, Code: apicode.InvalidAsk}
)

func (s *Server) RequireIssueV2(w http.ResponseWriter, r *http.Request, key string) bool {
	err := s.RefuseMissingIssueV2(r.Context(), key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
	}
	return err == nil
}

// RefuseMissingIssueV2 is the refusal of an issue that does not exist, or that the caller of ctx does
// not see, and nil for any other.
func (s *Server) RefuseMissingIssueV2(ctx context.Context, key string) error {
	err := pgx.ErrNoRows
	if !access.HidesIssue(ctx, key) {
		err = s.RefuseMissingIssueOnPool(ctx, key)
	}
	if err != nil {
		return IssueNotFoundOf(err, key)
	}
	return nil
}

// IssueProjectHook answers the project of the issue that an operation's path names, for the scope gate
// (routing.Hooks).
func IssueProjectHook(server func() *Server) func(context.Context, routing.PathValues) (string, bool, error) {
	return func(ctx context.Context, path routing.PathValues) (string, bool, error) {
		return IssueProject(ctx, server().Database(), path.PathValue("key"))
	}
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
