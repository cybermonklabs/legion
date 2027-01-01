package conversations

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	dispatchenvoy "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const replyForbiddenSession = "session may reply only to its own delivery, to one sent for a role it holds while it is live, or to one the listener handed it from a session it replaced"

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

type RoleHolderReply struct {
	route string
	named bool
}

func (r RoleHolderReply) Allows(route string) bool {
	return r.named && r.route == route
}

func (s *Server) roleHolderReplyOf(r *http.Request, actor model.Actor, id, query string, args ...any) (RoleHolderReply, error) {
	if _, err := uuid.Parse(id); err != nil {
		return RoleHolderReply{}, nil
	}
	var route string
	var attemptSession *string
	err := s.Deps.Store.Pool.QueryRow(r.Context(), query, append([]any{id}, args...)...).Scan(&route, &attemptSession)
	if errors.Is(err, pgx.ErrNoRows) {
		return RoleHolderReply{}, nil
	}
	if err != nil {
		return RoleHolderReply{}, fmt.Errorf("read the route and the attempt that the reply to %s answers: %w", id, err)
	}
	principal, err := s.CallerPrincipal(r)
	if err != nil {
		return RoleHolderReply{}, err
	}
	return s.LookUpRoleHolderReply(r.Context(), route, attemptSession, actor, principal)
}

func (s *Server) CallerPrincipal(r *http.Request) (string, error) {
	actor, resolved, err := s.BrokerCredentialActor(r)
	if err != nil {
		return "", err
	}
	if !resolved || actor.Credential == nil {
		return "", nil
	}
	return actor.Credential.Principal, nil
}

func (s *Server) LookUpRoleHolderReply(ctx context.Context, route string, attemptSession *string, actor model.Actor, actsFor string) (RoleHolderReply, error) {
	verdict := RoleHolderReply{route: route}
	parsed, err := model.ParseRoute(route)
	if err != nil || s.Deps.Envoy == nil || (attemptSession != nil && *attemptSession == actor.ID) {
		return verdict, nil
	}
	switch parsed.Kind {
	case "role":
		holder, err := s.Deps.Envoy.Role(ctx, parsed.ID)
		if errors.Is(err, dispatchenvoy.ErrUnavailable) {
			refusal := core.Errorf(apicode.EnvoyUnavailable,
				"the Envoy listener did not say who holds %s, so Dispatch cannot tell whether this session may answer this delivery", route)
			return verdict, core.DependencyRefusal(ctx, err, refusal, func() {
				s.Log().WarnContext(ctx, "dispatch: the Envoy listener did not say who holds a role",
					append([]any{"code", apicode.EnvoyUnavailable.Name(), "operation", core.RouteName(ctx)}, apirefusal.LogFields(err)...)...)
			})
		}
		verdict.named = err == nil && holder.SessionID == actor.ID && holder.State == dispatchenvoy.StateLive
	case "session":
		if attemptSession == nil {
			return verdict, nil
		}
		successors, err := s.Deps.Envoy.Successors(ctx, *attemptSession)
		if errors.Is(err, dispatchenvoy.ErrUnavailable) {
			refusal := core.Errorf(apicode.EnvoyUnavailable,
				"the Envoy listener did not say which sessions replaced the one this delivery went to, so Dispatch cannot tell whether this session may answer it")
			return verdict, core.DependencyRefusal(ctx, err, refusal, func() {
				s.Log().WarnContext(ctx, "dispatch: the Envoy listener did not say which sessions replaced a session",
					append([]any{"code", apicode.EnvoyUnavailable.Name(), "operation", core.RouteName(ctx)}, apirefusal.LogFields(err)...)...)
			})
		}
		if err == nil && successors.ReadPending {
			return verdict, core.Errorf(apicode.EnvoyUnavailable,
				"the Envoy listener cannot yet read which sessions replaced the one this delivery went to, so Dispatch cannot tell whether this session may answer it")
		}
		verdict.named = err == nil && slices.Contains(successors.Successors, actor.ID) && actsForSuccessorPrincipal(actor, actsFor, successors.Principal)
	}
	return verdict, nil
}

func actsForSuccessorPrincipal(actor model.Actor, actsFor, principal string) bool {
	if !actor.Proven {
		return true
	}
	return actsFor != "" && actsFor == principal
}
