package issues

import (
	"net/http"
	"reflect"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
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
	if !reflect.DeepEqual(core.BrokerSessionActor(caller), prior) {
		return core.Errorf(apicode.BrokerTokenNotASession, "the secrets broker no longer attests the same session authority")
	}
	return core.CheckBrokerSessionAssignment(r.Context(), q, caller)
}
