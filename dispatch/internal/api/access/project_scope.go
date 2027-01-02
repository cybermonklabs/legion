package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

func AddressesOneSession(route core.ApiRoute) bool {
	return route.Scope == routing.ScopeSession && route.SessionPath != ""
}

func (s *Server) SignInRequired(r *http.Request) (string, bool, error) {
	actor, broker, err := s.BrokerCredentialActor(r)
	if err != nil || core.SignInRefusal(actor, broker) == nil {
		return "", false, err
	}
	return *actor.Service, true, nil
}
