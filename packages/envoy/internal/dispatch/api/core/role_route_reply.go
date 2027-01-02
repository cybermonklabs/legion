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
	verdict := RoleHolderReply{RouteForAPI: route}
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
		verdict.Named = err == nil && holder.SessionID == actor.ID && holder.State == dispatchenvoy.StateLive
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
		verdict.Named = err == nil && slices.Contains(successors.Successors, actor.ID) && actsForSuccessorPrincipal(actor, actsFor, successors.Principal)
	}
	return verdict, nil
}
