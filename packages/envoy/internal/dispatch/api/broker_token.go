package api

import (
	"context"
	"errors"

	"net/http"
	"reflect"

	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

func (s *server) brokerTokenStillLive(r *http.Request) error {
	if s.Deps.BrokerTokens == nil {
		return core.ErrNoBrokerConfigured()
	}
	admitted, _, found := core.AdmittedCallerOf(r)
	kept, socket := r.Context().Value(core.BrokerSocketKeptKey{}).(*core.BrokerSocketKept)
	var from time.Time
	if socket {
		admitted, from = kept.Admitted(), kept.Get()
	} else if !found {
		return core.ErrNoAdmittedCaller
	}
	if from.IsZero() {
		from = s.Clock().Now()
	}
	window := s.Deps.CredentialCheck
	if window <= 0 {
		window = defaultCredentialCheck
	}
	checkCtx, cancel := s.Clock().WithDeadline(r.Context(), from.Add(window))
	defer cancel()

	caller, nextKept, err := s.Deps.BrokerTokens.LiveKeptUntil(checkCtx, r)
	if err == nil {
		if err := requireSameBrokerActor(caller, admitted); err != nil {
			return err
		}
		if socket {
			kept.Set(nextKept)
		}
		return nil
	}
	if errors.Is(err, ciphertoken.ErrBrokerUnreachable) && errors.Is(checkCtx.Err(), context.DeadlineExceeded) && r.Context().Err() == nil {
		return errCheckPastBound
	}
	return err
}

func (s *server) recheckBrokerWriter(r *http.Request, q core.Queryer, prior model.Actor) error {
	if _, presented := ciphertoken.Presented(r); !presented {
		return nil
	}
	if s.Deps.BrokerTokens == nil || prior.Credential == nil {
		return core.ErrNoBrokerConfigured()
	}
	defer core.AuthTimeOf(r.Context()).Span()()
	caller, err := s.Deps.BrokerTokens.RecheckCurrent(r.Context(), r, prior.Credential.KeyThumbprint)
	if err != nil {
		return s.VerifyRefusal(r, err)
	}
	if err := requireSameBrokerActor(caller, prior); err != nil {
		return err
	}
	return core.CheckBrokerSessionAssignment(r.Context(), q, caller)
}

func requireSameBrokerActor(caller ciphertoken.Caller, admitted model.Actor) error {
	if !reflect.DeepEqual(core.BrokerSessionActor(caller), admitted) {
		return core.Errorf(apicode.BrokerTokenNotASession, "the secrets broker no longer attests the same session authority")
	}
	return nil
}

const brokerResultsWriterPrefix = "ci-results:"
