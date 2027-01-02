package access

import (
	"context"
	"errors"

	"net/http"

	"time"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) BrokerTokenStillLive(r *http.Request) error {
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
		window = DefaultCredentialCheck
	}
	checkCtx, cancel := s.Clock().WithDeadline(r.Context(), from.Add(window))
	defer cancel()

	caller, nextKept, err := s.Deps.BrokerTokens.LiveKeptUntil(checkCtx, r)
	if err == nil {
		if err := core.CheckBrokerSessionAssignment(store.WithSystemWork(checkCtx), s.Deps.Store.Pool, caller); err != nil {
			return err
		}
		if err := core.RequireSameBrokerActor(caller, admitted); err != nil {
			return err
		}
		if socket {
			kept.Set(nextKept)
		}
		return nil
	}
	if errors.Is(err, ciphertoken.ErrBrokerUnreachable) && errors.Is(checkCtx.Err(), context.DeadlineExceeded) && r.Context().Err() == nil {
		return ErrCheckPastBound
	}
	return err
}
