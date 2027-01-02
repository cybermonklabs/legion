package core

import (
	"context"
	"errors"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type RoleHolderReply struct {
	route string
	named bool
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

// CallerPrincipal is the principal of the admitted caller's token, and empty where the caller holds none.
func CallerPrincipal(ctx context.Context) (string, error) {
	caller, _, ok := AdmittedCallerIn(ctx)
	if !ok {
		return "", ErrNoAdmittedCaller
	}
	if caller.Credential == nil {
		return "", nil
	}
	return caller.Credential.Principal, nil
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
			refusal := Errorf(apicode.EnvoyUnavailable,
				"the Envoy listener did not say who holds %s, so Dispatch cannot tell whether this session may answer this delivery", route)
			return verdict, DependencyRefusal(ctx, err, refusal, func() {
				s.Log().WarnContext(ctx, "dispatch: the Envoy listener did not say who holds a role",
					append([]any{"code", apicode.EnvoyUnavailable.Name(), "operation", RouteName(ctx)}, apirefusal.LogFields(err)...)...)
			})
		}
		verdict.named = err == nil && holder.SessionID == actor.ID && holder.State == dispatchenvoy.StateLive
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

func actsForSuccessorPrincipal(actor model.Actor, actsFor, principal string) bool {
	if !actor.Proven {
		return true
	}
	return actsFor != "" && actsFor == principal
}
