package access

import (
	"context"
	"errors"

	"net/http"

	"time"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (s *Server) BrokerTokenStillLive(r *http.Request) error {
	if s.Deps.BrokerTokens == nil {
		return core.ErrNoBrokerConfigured()
	}
	kept, _ := r.Context().Value(core.BrokerSocketKeptKey{}).(*core.BrokerSocketKept)
	var from time.Time
	if kept != nil {
		from = kept.Get()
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
		if err := core.CheckBrokerSessionAssignment(checkCtx, s.Deps.Store.Pool, caller); err != nil {
			return err
		}
		if kept != nil {
			if err := core.RequireSameBrokerActor(caller, kept.Admitted()); err != nil {
				return err
			}
			kept.Set(nextKept)
		}
		return nil
	}
	if errors.Is(err, ciphertoken.ErrBrokerUnreachable) && errors.Is(checkCtx.Err(), context.DeadlineExceeded) && r.Context().Err() == nil {
		return ErrCheckPastBound
	}
	return err
}
