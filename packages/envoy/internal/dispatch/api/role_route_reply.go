package api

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
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolefence"
)

const replyForbiddenSession = "session may reply only to its own delivery, to one sent for a role it holds while it is live, or to one the listener handed it from a session it replaced"

func attemptIsFor(attemptSession, session string) bool {
	return attemptSession != "" && attemptSession == session
}

type roleHolderReply struct {
	route string
	named bool
	epoch uint64
}

func (r roleHolderReply) allows(route string) bool {
	return r.named && r.route == route
}

func (s *server) roleHolderReplyOf(r *http.Request, actor model.Actor, id, query string, args ...any) (roleHolderReply, error) {
	if _, err := uuid.Parse(id); err != nil {
		return roleHolderReply{}, nil
	}
	var route string
	var attemptSession *string
	err := s.Deps.Store.Pool.QueryRow(r.Context(), query, append([]any{id}, args...)...).Scan(&route, &attemptSession)
	if errors.Is(err, pgx.ErrNoRows) {
		return roleHolderReply{}, nil
	}
	if err != nil {
		return roleHolderReply{}, fmt.Errorf("read the route and the attempt that the reply to %s answers: %w", id, err)
	}
	principal, err := s.callerPrincipal(r)
	if err != nil {
		return roleHolderReply{}, err
	}
	return s.lookUpRoleHolderReply(r.Context(), route, attemptSession, actor, principal)
}

type roleReplier struct {
	reply roleHolderReply
	kept  keptRoleReplier
	again bool
}

func (by roleReplier) epochFor(target, attemptSession, state, session string, stored uint64) (epoch uint64, takesKept bool) {
	switch {
	case by.kept.takes(target, attemptSession, state, session):
		return by.kept.epoch, true
	case !by.again && attemptIsFor(attemptSession, session):
		return stored, false
	}
	return by.reply.epoch, false
}

func (s *server) callerPrincipal(r *http.Request) (string, error) {
	actor, resolved, err := s.BrokerCredentialActor(r)
	if err != nil {
		return "", err
	}
	if !resolved || actor.Credential == nil {
		return "", nil
	}
	return actor.Credential.Principal, nil
}

func (s *server) lookUpRoleHolderReply(ctx context.Context, route string, attemptSession *string, actor model.Actor, actsFor string) (roleHolderReply, error) {
	verdict := roleHolderReply{route: route}
	parsed, err := model.ParseRoute(route)
	if err != nil || s.Deps.Envoy == nil || (attemptSession != nil && *attemptSession == actor.ID) {
		return verdict, nil
	}
	switch parsed.Kind {
	case "role":
		holder, err := s.Deps.Envoy.Role(ctx, parsed.ID)
		if errors.Is(err, dispatchenvoy.ErrUnavailable) {
			return verdict, roleHolderUnread(route, err)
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
			return verdict, core.Errorf(apicode.EnvoyUnavailable,
				"the Envoy listener did not say which sessions replaced %s, so Dispatch cannot tell whether this session may answer this delivery: %s", *attemptSession, err.Error())
		}
		if err == nil && successors.ReadPending {
			return verdict, core.Errorf(apicode.EnvoyUnavailable,
				"the Envoy listener cannot yet read which sessions replaced %s, so Dispatch cannot tell whether this session may answer this delivery", *attemptSession)
		}
		verdict.named = err == nil && slices.Contains(successors.Successors, actor.ID) && actsForSuccessorPrincipal(actor, actsFor, successors.Principal)
	}
	return verdict, nil
}

func roleHolderUnread(route string, err error) error {
	return core.Errorf(apicode.EnvoyUnavailable,
		"Envoy did not say who holds %s, so Dispatch cannot tell whether this session may answer this delivery: %s", route, err.Error())
}

func (s *server) answerForRole(ctx context.Context, actor model.Actor, by roleReplier, answer func(by roleReplier) (superseded string)) error {
	role := answer(by)
	if role == "" {
		return nil
	}
	route := "role:" + role
	holder, err := s.Deps.RoleHolders.Holder(ctx, role)
	switch {
	case err == nil && holder.SessionID == actor.ID && holder.State == dispatchenvoy.StateLive:
		if answer(roleReplier{
			reply: roleHolderReply{route: route, named: true, epoch: holder.Epoch},
			kept:  keptRoleReplier{target: route, holder: actor.ID, epoch: holder.Epoch},
			again: true,
		}) == "" {
			return nil
		}
	case err != nil && !errors.Is(err, dispatchenvoy.ErrNoRoleHolder):
		return roleHolderUnread(route, err)
	}
	return core.Errorf(apicode.RoleHolderSuperseded,
		"another session has held %s and acted for it since this session did, so this answer is not the role's", route)
}

func (s *server) raiseRole(ctx context.Context, tx pgx.Tx, target string, epoch uint64) (superseded string, err error) {
	return s.fenceRole(target, epoch, func(role string) error { return rolefence.Raise(ctx, tx, role, epoch) })
}

func (s *server) checkRole(ctx context.Context, q core.Queryer, target string, epoch uint64) (superseded string, err error) {
	return s.fenceRole(target, epoch, func(role string) error { return rolefence.Check(ctx, q, role, epoch) })
}

func (s *server) fenceRole(target string, epoch uint64, fence func(role string) error) (superseded string, err error) {
	role := routeRole(target)
	if s.Deps.RoleHolders == nil || role == "" || epoch == 0 {
		return "", nil
	}
	err = fence(role)
	if errors.Is(err, rolefence.ErrSuperseded) {
		return role, nil
	}
	return "", err
}

func actsForSuccessorPrincipal(actor model.Actor, actsFor, principal string) bool {
	if !actor.Proven {
		return true
	}
	return actsFor != "" && actsFor == principal
}
