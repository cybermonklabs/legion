package requestkit

import (
	"context"

	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

func (s *Server) CallerOf(r *http.Request) (core.RuleCaller, error) {
	actor, human, ok := core.AdmittedCallerOf(r)
	if !ok {
		return core.RuleCaller{}, core.ErrNoAdmittedCaller
	}
	caller := core.RuleCaller{Actor: actor, Human: human, Credential: actor.Credential}
	var err error
	if _, caller.Broker, err = s.BrokerCredentialActor(r); err != nil {
		return core.RuleCaller{}, err
	}
	if caller.Project, err = s.CallerProject(r); err != nil {
		return core.RuleCaller{}, err
	}
	if caller.Session, _, err = s.CallerSession(r); err != nil {
		return core.RuleCaller{}, err
	}
	return caller, nil
}

func StepActingPerson(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (model.Actor, error) {
	if err := core.RouteScopeRefusal(caller.Credential, routing.Scopes{model.ScopePerson}); err != nil {
		return model.Actor{}, err
	}
	return core.ActingPersonOf(ctx, q, caller.Actor, step.Decoded.SessionSent())
}
