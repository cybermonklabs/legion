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

const replyForbiddenSession = "an agent may reply only to its own delivery, to one sent for a role it holds while it is live, or to one the listener handed it from an agent it replaced"

func AttemptIsFor(attemptSession, session string) bool {
	return attemptSession != "" && attemptSession == session
}

// answeredBy is the session that an attempt for target names once replier's first reply or report is recorded.
// Whoever answers has the post, so an attempt that names nobody names it. So does one of a role that is still
// pending at the role service: the session it names may have had nothing, since the answer to that send was
// lost. At the listener's way an attempt of a role names the session that its send goes to, or nobody, and an
// answer changes neither. A call that records no answer names nobody. A session that an attempt names may
// answer it for good (AttemptIsFor).
func (s *Server) answeredBy(target, named, state, replier string) string {
	throughService := s.throughRoleService(target, false)
	if routeRole(target) != "" && !throughService {
		return named
	}
	if named == "" || throughService && state == model.DeliveryStatePending {
		return replier
	}
	return named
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
