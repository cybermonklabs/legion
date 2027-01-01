package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func AddressesOneSession(route core.ApiRoute) bool {
	return route.Scope == core.ScopeSessionForAPI && route.SessionPath != ""
}

func (s *Server) SignInRequired(r *http.Request) (string, bool, error) {
	actor, broker, err := s.BrokerCredentialActor(r)
	if err != nil || core.SignInRefusal(actor, broker) == nil {
		return "", false, err
	}
	return *actor.Service, true, nil
}
