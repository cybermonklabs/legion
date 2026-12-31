package api

import (
	"context"

	"net/http"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (s *server) decideBrokerToken(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, presented := ciphertoken.Presented(r); !presented {
			handler(w, r)
			return
		}
		timed := core.AuthTimeOf(r.Context())
		timed.Start()
		timed.Name(core.CredentialBrokerToken, nil, r)
		actor, human, err := s.BrokerTokenActor(r)
		if err == nil {
			s.CredentialResolved(r)
		}
		timed.Stop()
		if err == nil {
			core.HoldCaller(r.Context(), actor, human)
		}
		decided := core.ResolvedCaller{Actor: actor, Human: human, Err: err}
		handler(w, r.WithContext(context.WithValue(r.Context(), core.ResolvedCallerKey{}, decided)))
	}
}

func (s *server) trackBrokerSocketKept(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, presented := ciphertoken.Presented(r); presented && s.Deps.BrokerTokens != nil {
			r = r.WithContext(context.WithValue(r.Context(), core.BrokerSocketKeptKey{}, &core.BrokerSocketKept{}))
		}
		handler(w, r)
	}
}

func (s *server) callerResolvesAgain(r *http.Request) error {
	if _, hosted := core.HostedCICallerOf(r.Context()); hosted {
		defer core.AuthTimeOf(r.Context()).Span()()
		if err := core.HostedCITokenStands(r.Context(), &s.Deps, r); err != nil {
			return err
		}
		s.CredentialResolved(r)
		return nil
	}
	if _, presented := ciphertoken.Presented(r); !presented {
		return s.CallerStillResolves(r)
	}
	defer core.AuthTimeOf(r.Context()).Span()()
	if err := s.BrokerCallerStands(r.Context(), r.Context(), s.Deps.Store.Pool, r); err != nil {
		return err
	}
	s.CredentialResolved(r)
	return nil
}
