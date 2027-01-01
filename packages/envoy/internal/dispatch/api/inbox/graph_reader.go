package inbox

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (s *Server) RequestCredentialArgument(r *http.Request) ([]byte, error) {
	return core.CredentialArgumentIn(r.Context())
}
