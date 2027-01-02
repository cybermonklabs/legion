package core

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
)

func (s *Server) BrokerCredentialActor(r *http.Request) (model.Actor, bool, error) {
	actor, _, ok := AdmittedCallerOf(r)
	if !ok {
		return model.Actor{}, false, ErrNoAdmittedCaller
	}
	if _, presented := ciphertoken.Presented(r); !presented {
		return model.Actor{}, false, nil
	}
	return actor, true, nil
}

// CallerProject is the project that the request's broker token is bound to. Every other
// credential is bound to none.
func (s *Server) CallerProject(r *http.Request) (ProjectTie, error) {
	actor, _, ok := AdmittedCallerOf(r)
	if !ok {
		return ProjectTie{}, ErrNoAdmittedCaller
	}
	return ProjectOfCaller(r, actor), nil
}

func (s *Server) CallerSession(r *http.Request) (string, bool, error) {
	actor, broker, err := s.BrokerCredentialActor(r)
	if err != nil {
		return "", false, err
	}
	if !broker || actor.Kind != "session" || actor.ID == "" {
		return "", false, nil
	}
	return actor.ID, true, nil
}
