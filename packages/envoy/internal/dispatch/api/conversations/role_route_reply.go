package conversations

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const replyForbiddenSession = "session may reply only to its own delivery, to one sent for a role it holds while it is live, or to one the listener handed it from a session it replaced"

func AttemptIsFor(attemptSession, session string) bool {
	return attemptSession != "" && attemptSession == session
}

func (s *Server) roleHolderReplyOf(r *http.Request, actor model.Actor, id, query string, args ...any) (core.RoleHolderReply, error) {
	if _, err := uuid.Parse(id); err != nil {
		return core.RoleHolderReply{}, nil
	}
	var route string
	var attemptSession *string
	err := s.Deps.Store.Pool.QueryRow(r.Context(), query, append([]any{id}, args...)...).Scan(&route, &attemptSession)
	if errors.Is(err, pgx.ErrNoRows) {
		return core.RoleHolderReply{}, nil
	}
	if err != nil {
		return core.RoleHolderReply{}, fmt.Errorf("read the route and the attempt that the reply to %s answers: %w", id, err)
	}
	principal, err := s.CallerPrincipal(r)
	if err != nil {
		return core.RoleHolderReply{}, err
	}
	return s.LookUpRoleHolderReply(r.Context(), route, attemptSession, actor, principal)
}
