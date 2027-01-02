package requestkit

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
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
