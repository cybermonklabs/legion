package plans

import (
	"net/http"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) RecheckBrokerWriter(r *http.Request, prior model.Actor) error {
	if _, presented := ciphertoken.Presented(r); !presented {
		return nil
	}
	if s.Deps.BrokerTokens == nil || prior.Credential == nil {
		return core.ErrNoBrokerConfigured()
	}
	defer core.AuthTimeOf(r.Context()).Span()()
	return s.AskCredential(r, func() error {
		caller, err := s.Deps.BrokerTokens.RecheckCurrent(r.Context(), r, prior.Credential.KeyThumbprint)
		if err != nil {
			return s.VerifyRefusal(r, err)
		}
		if err := core.RequireSameBrokerActor(caller, prior); err != nil {
			return err
		}
		return core.CheckBrokerSessionAssignment(store.WithSystemWork(r.Context()), s.Deps.Store.Pool, caller)
	})
}
