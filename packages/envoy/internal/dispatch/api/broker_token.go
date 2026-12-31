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
		r = core.WithBorrowedToken(r)
		timed := core.AuthTimeOf(r.Context())
		timed.Start()
		timed.Name(core.CredentialBrokerToken, nil, r)
		actor, human, err := s.BrokerTokenActor(r)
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
	if _, presented := ciphertoken.Presented(r); !presented {
		return s.CallerStillResolves(r)
	}
	defer core.AuthTimeOf(r.Context()).Span()()
	caller, _, err := s.Deps.BrokerTokens.LiveKeptUntil(r.Context(), r)
	if err != nil {
		return s.VerifyRefusal(r, err)
	}
	if err := core.CheckBrokerSessionAssignment(r.Context(), s.Deps.Store.Pool, caller); err != nil {
		return err
	}
	if _, _, err := s.Deps.BrokerTokens.LiveKeptUntil(r.Context(), r); err != nil {
		return s.VerifyRefusal(r, err)
	}
	return nil
}
