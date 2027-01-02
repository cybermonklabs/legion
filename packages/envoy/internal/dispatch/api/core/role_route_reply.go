package core

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type RoleHolderReply struct {
	route      string
	named      bool
	ownAttempt bool
	epoch      uint64
}

// HeldRole is the verdict on a session that is live and holds route's role under epoch.
func HeldRole(route string, epoch uint64) RoleHolderReply {
	return RoleHolderReply{route: route, named: true, epoch: epoch}
}

func (r RoleHolderReply) Allows(route string) bool {
	return r.named && r.route == route
}

// Route is the only route that Allows takes, and empty where it takes none.
func (r RoleHolderReply) Route() string {
	if !r.named {
		return ""
	}
	return r.route
}

// Epoch is the one under which the session holds the role, and 0 where it holds none or nobody told its epoch.
func (r RoleHolderReply) Epoch() uint64 { return r.epoch }

// OwnAttempt is whether the attempt named the session, so that nobody asked who holds the role.
func (r RoleHolderReply) OwnAttempt() bool { return r.ownAttempt }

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
	if verdict.ownAttempt = attemptSession != nil && *attemptSession == actor.ID; verdict.ownAttempt {
		return verdict, nil
	}
	parsed, err := model.ParseRoute(route)
	if err != nil || s.Deps.Envoy == nil {
		return verdict, nil
	}
	switch parsed.Kind {
	case "role":
		holder, err := s.Deps.Envoy.Role(ctx, parsed.ID)
		if errors.Is(err, dispatchenvoy.ErrUnavailable) {
			return verdict, s.RoleHolderUnread(ctx, route, err)
		}
		if err == nil && holder.SessionID == actor.ID && holder.State == dispatchenvoy.StateLive {
			verdict = HeldRole(route, holder.HolderEpoch)
		}
	case "session":
		if attemptSession == nil {
			return verdict, nil
		}
		successors, err := s.Deps.Envoy.Successors(ctx, *attemptSession)
		if errors.Is(err, dispatchenvoy.ErrUnavailable) {
			refusal := Errorf(apicode.EnvoyUnavailable,
				"the Envoy listener did not say which sessions replaced the one this delivery went to, so Dispatch cannot tell whether this session may answer it")
			return verdict, DependencyRefusal(ctx, err, refusal, func() {
				s.Log().WarnContext(ctx, "dispatch: the Envoy listener did not say which sessions replaced a session",
					append([]any{"code", apicode.EnvoyUnavailable.Name(), "operation", RouteName(ctx)}, apirefusal.LogFields(err)...)...)
			})
		}
		if err == nil && successors.ReadPending {
			return verdict, Errorf(apicode.EnvoyUnavailable,
				"the Envoy listener cannot yet read which sessions replaced the one this delivery went to, so Dispatch cannot tell whether this session may answer it")
		}
		verdict.named = err == nil && slices.Contains(successors.Successors, actor.ID) && actsForSuccessorPrincipal(actor, actsFor, successors.Principal)
	}
	return verdict, nil
}

// RoleHolderUnread refuses what needs the holder of route's role, which err says that nobody told.
func (s *Server) RoleHolderUnread(ctx context.Context, route string, err error) error {
	refusal := Errorf(apicode.EnvoyUnavailable,
		"Envoy did not say who holds %s, so Dispatch cannot tell whether this session may answer this delivery", route)
	return DependencyRefusal(ctx, err, refusal, func() {
		s.Log().WarnContext(ctx, "dispatch: Envoy did not say who holds a role",
			append([]any{"code", apicode.EnvoyUnavailable.Name(), "operation", RouteName(ctx)}, apirefusal.LogFields(err)...)...)
	})
}

func actsForSuccessorPrincipal(actor model.Actor, actsFor, principal string) bool {
	if !actor.Proven {
		return true
	}
	return actsFor != "" && actsFor == principal
}
