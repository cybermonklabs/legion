package core

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
)

func (s *Server) BrowserPrincipal(r *http.Request, person string) (principal auth.Principal, verified, served bool, err error) {
	principals, served := s.Deps.Identity.(identity.PrincipalIdentity)
	if !served {
		return auth.Principal{}, false, false, nil
	}
	principal, verified, err = TimePrincipal(principals, r, person)
	return principal, verified, true, err
}
