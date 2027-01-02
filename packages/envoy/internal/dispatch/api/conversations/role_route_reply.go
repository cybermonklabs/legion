package conversations

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolefence"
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
	epoch uint64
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

type roleReplier struct {
	reply RoleHolderReply
	kept  KeptRoleReplier
	again bool
}

func (by roleReplier) epochFor(target, attemptSession, state, session string, stored uint64) (epoch uint64, takesKept bool) {
	switch {
	case by.kept.Takes(target, attemptSession, state, session):
		return by.kept.epoch, true
	case !by.again && AttemptIsFor(attemptSession, session):
		return stored, false
	}
	return by.reply.epoch, false
}

func epochBeside(session, replier string, epoch, stored uint64) uint64 {
	if session == replier && epoch != 0 {
		return epoch
	}
	return stored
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
			return verdict, s.roleHolderUnread(ctx, route, err)
		}
		verdict.named = err == nil && holder.SessionID == actor.ID && holder.State == dispatchenvoy.StateLive
		if verdict.named {
			verdict.epoch = holder.HolderEpoch
		}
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

func (s *Server) roleHolderUnread(ctx context.Context, route string, err error) error {
	refusal := core.Errorf(apicode.EnvoyUnavailable,
		"Envoy did not say who holds %s, so Dispatch cannot tell whether this session may answer this delivery", route)
	return core.DependencyRefusal(ctx, err, refusal, func() {
		s.Log().WarnContext(ctx, "dispatch: Envoy did not say who holds a role",
			append([]any{"code", apicode.EnvoyUnavailable.Name(), "operation", core.RouteName(ctx)}, apirefusal.LogFields(err)...)...)
	})
}

func (s *Server) answerForRole(ctx context.Context, actor model.Actor, by roleReplier, answer func(by roleReplier) (superseded string)) error {
	role := answer(by)
	if role == "" {
		return nil
	}
	route := "role:" + role
	holder, err := s.Deps.Envoy.Role(ctx, role)
	switch {
	case errors.Is(err, dispatchenvoy.ErrNoRoleHolder):
	case err != nil:
		return s.roleHolderUnread(ctx, route, err)
	case holder.SessionID == actor.ID && holder.State == dispatchenvoy.StateLive:
		if answer(roleReplier{
			reply: RoleHolderReply{route: route, named: true, epoch: holder.HolderEpoch},
			kept:  KeptRoleReplier{target: route, holder: actor.ID, epoch: holder.HolderEpoch},
			again: true,
		}) == "" {
			return nil
		}
	}
	return core.Errorf(apicode.RoleHolderSuperseded,
		"another session has held %s and acted for it since this session did, so this answer is not the role's", route)
}

func (s *Server) heldEpoch(target string, epoch uint64) uint64 {
	if !s.throughRoleService(target, false) {
		return 0
	}
	return epoch
}

func (s *Server) raiseRole(ctx context.Context, tx pgx.Tx, target string, epoch uint64) (superseded string, err error) {
	if s.heldEpoch(target, epoch) == 0 {
		return "", nil
	}
	role := routeRole(target)
	err = rolefence.Raise(ctx, tx, role, epoch)
	if errors.Is(err, rolefence.ErrSuperseded) {
		return role, nil
	}
	return "", err
}

func (s *Server) fenceAnswered(
	ctx context.Context, tx pgx.Tx, target string, answered listenerAnswered, lock func() error,
) (epoch uint64, superseded bool, err error) {
	epoch = s.heldEpoch(target, answered.epoch)
	if !answered.raises || epoch == 0 {
		return epoch, false, nil
	}
	if err := lock(); err != nil {
		return 0, false, err
	}
	role, err := s.raiseRole(ctx, tx, target, epoch)
	if err != nil || role != "" {
		return 0, role != "", err
	}
	return epoch, false, nil
}

func actsForSuccessorPrincipal(actor model.Actor, actsFor, principal string) bool {
	if !actor.Proven {
		return true
	}
	return actsFor != "" && actsFor == principal
}
