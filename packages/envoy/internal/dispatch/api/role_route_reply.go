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
	err := s.deps.Store.Pool.QueryRow(r.Context(), query, append([]any{id}, args...)...).Scan(&route, &attemptSession)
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

func (s *server) callerPrincipal(r *http.Request) (string, error) {
	actor, resolved, err := s.brokerCredentialActor(r)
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
	if err != nil || s.deps.Envoy == nil || (attemptSession != nil && *attemptSession == actor.ID) {
		return verdict, nil
	}
	switch parsed.Kind {
	case "role":
		holder, err := s.deps.Envoy.Role(ctx, parsed.ID)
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
		successors, err := s.deps.Envoy.Successors(ctx, *attemptSession)
		if errors.Is(err, dispatchenvoy.ErrUnavailable) {
			return verdict, errorf(apicode.EnvoyUnavailable,
				"the Envoy listener did not say which sessions replaced %s, so Dispatch cannot tell whether this session may answer this delivery: %s", *attemptSession, err.Error())
		}
		if err == nil && successors.ReadPending {
			return verdict, errorf(apicode.EnvoyUnavailable,
				"the Envoy listener cannot yet read which sessions replaced %s, so Dispatch cannot tell whether this session may answer this delivery", *attemptSession)
		}
		verdict.named = err == nil && slices.Contains(successors.Successors, actor.ID) && actsForSuccessorPrincipal(actor, actsFor, successors.Principal)
	}
	return verdict, nil
}

func roleHolderUnread(route string, err error) error {
	return errorf(apicode.EnvoyUnavailable,
		"Envoy did not say who holds %s, so Dispatch cannot tell whether this session may answer this delivery: %s", route, err.Error())
}

func (s *server) answerForRole(w http.ResponseWriter, r *http.Request, actor model.Actor, reply func(held *roleHolderReply) (superseded string)) {
	role := reply(nil)
	if role == "" {
		return
	}
	route := "role:" + role
	holder, err := s.deps.RoleHolders.Holder(r.Context(), role)
	switch {
	case err == nil && holder.SessionID == actor.ID && holder.State == dispatchenvoy.StateLive:
		if reply(&roleHolderReply{route: route, named: true, epoch: holder.Epoch}) == "" {
			return
		}
	case err != nil && !errors.Is(err, dispatchenvoy.ErrNoRoleHolder):
		s.writeHandlerError(w, r, roleHolderUnread(route, err))
		return
	}
	writeError(w, r, apicode.RoleHolderSuperseded,
		"another session has held "+route+" and acted for it since this session did, so this answer is not the role's")
}

func (s *server) raiseRole(ctx context.Context, tx pgx.Tx, target string, epoch uint64) (superseded string, err error) {
	role := routeRole(target)
	if s.deps.RoleHolders == nil || role == "" || epoch == 0 {
		return "", nil
	}
	err = rolefence.Raise(ctx, tx, role, epoch)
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
