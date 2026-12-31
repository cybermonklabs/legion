package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) RecheckBrokerWriter(r *http.Request, q core.Queryer, prior model.Actor) error {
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
	if err := core.CheckBrokerAuthority(core.BrokerSessionActor(caller), prior); err != nil {
		return err
	}
	return core.CheckBrokerSessionAssignment(r.Context(), q, caller)
}
