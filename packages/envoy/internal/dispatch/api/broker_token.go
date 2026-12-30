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

func (s *server) callerStillResolves(r *http.Request) error {
	if _, presented := ciphertoken.Presented(r); presented {
		return s.BrokerTokenCheck(r)
	}
	_, _, err := s.OptionalActor(r)
	return err
}

func (s *server) brokerTokenStillLive(r *http.Request) error {
	kept, _ := r.Context().Value(core.BrokerSocketKeptKey{}).(*core.BrokerSocketKept)
	var from time.Time
	if kept != nil {
		from = kept.Get()
	}
	if from.IsZero() {
		from = s.Clock().Now()
	}
	return s.brokerTokenLiveFrom(r, kept, from)
}

func (s *server) brokerTokenLiveFrom(r *http.Request, kept *core.BrokerSocketKept, from time.Time) error {
	if s.Deps.BrokerTokens == nil {
		return core.ErrNoBrokerConfigured()
	}
	window := s.Deps.CredentialCheck
	if window <= 0 {
		window = defaultCredentialCheck
	}
	checkCtx, cancel := s.Clock().WithDeadline(r.Context(), from.Add(window))
	defer cancel()

	_, nextKept, err := s.Deps.BrokerTokens.LiveKeptUntil(checkCtx, r)
	if err == nil {
		if kept != nil {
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
	caller, err := s.Deps.BrokerTokens.RecheckCurrent(r.Context(), r, prior.Credential.KeyThumbprint)
	if err != nil {
		return s.VerifyRefusal(err)
	}
	// The mark owner is claim metadata, not an authority this recheck judges: while a request is in
	// flight a broker that starts or stops naming the owner must not refuse a still-valid writer.
	if !reflect.DeepEqual(actorWithoutMarkOwner(core.BrokerSessionActor(caller)), actorWithoutMarkOwner(prior)) {
		return core.Errorf(apicode.BrokerTokenNotASession, "the secrets broker no longer attests the same session authority")
	}
	return core.CheckBrokerSessionAssignment(r.Context(), q, caller)
}

func actorWithoutMarkOwner(actor model.Actor) model.Actor {
	if actor.Credential == nil || actor.Credential.MarkOwner == nil {
		return actor
	}
	credential := *actor.Credential
	credential.MarkOwner = nil
	actor.Credential = &credential
	return actor
}

const brokerResultsWriterPrefix = "ci-results:"
