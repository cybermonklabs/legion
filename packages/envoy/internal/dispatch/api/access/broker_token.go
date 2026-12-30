package access

import (
	"context"
	"errors"

	"net/http"

	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (s *Server) CallerStillResolves(r *http.Request) error {
	if _, presented := ciphertoken.Presented(r); presented {
		return s.BrokerTokenCheck(r)
	}
	_, _, err := s.OptionalActor(r)
	return err
}

func (s *Server) BrokerTokenStillLive(r *http.Request) error {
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

func (s *Server) brokerTokenLiveFrom(r *http.Request, kept *core.BrokerSocketKept, from time.Time) error {
	if s.Deps.BrokerTokens == nil {
		return core.ErrNoBrokerConfigured()
	}
	window := s.Deps.CredentialCheck
	if window <= 0 {
		window = DefaultCredentialCheck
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
		return ErrCheckPastBound
	}
	return err
}
