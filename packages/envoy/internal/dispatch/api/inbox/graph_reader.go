package inbox

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (s *Server) RequestCredentialArgument(r *http.Request) ([]byte, error) {
	return core.CredentialArgumentIn(r.Context())
}
