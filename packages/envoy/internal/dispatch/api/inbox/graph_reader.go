package inbox

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (s *Server) RequestCredentialArgument(r *http.Request) ([]byte, error) {
	caller, _, ok := core.AdmittedCallerOf(r)
	if !ok {
		return nil, core.ErrNoAdmittedCaller
	}
	return access.CredentialArgument(caller)
}
