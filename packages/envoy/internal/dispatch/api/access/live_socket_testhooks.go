//go:build testhooks

package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (s *Server) disconnectLiveSockets(w http.ResponseWriter, r *http.Request) {
	s.shutLiveSockets(w, r, core.HookDisconnectSockets)
}

func (s *Server) rotateLiveSockets(w http.ResponseWriter, r *http.Request) {
	s.shutLiveSockets(w, r, core.HookRotateSockets)
}

func (s *Server) shutLiveSockets(w http.ResponseWriter, r *http.Request, hook string) {
	s.RunTestHookEverywhere(w, r, core.TestHookCall{Hook: hook})
}
