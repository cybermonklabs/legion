package github

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

// BrowserPrincipal is the verified principal that r's browser sign-in names for person. served is false
// where the deployment's sign-in names none.
func (s *Server) BrowserPrincipal(r *http.Request, person string) (principal auth.Principal, verified, served bool, err error) {
	principals, served := s.Deps.Identity.(identity.PrincipalIdentity)
	if !served {
		return auth.Principal{}, false, false, nil
	}
	principal, verified, err = core.TimePrincipal(principals, r, person)
	return principal, verified, true, err
}
