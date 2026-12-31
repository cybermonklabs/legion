package access

import (
	"context"
	"errors"

	"net/http"

	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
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
