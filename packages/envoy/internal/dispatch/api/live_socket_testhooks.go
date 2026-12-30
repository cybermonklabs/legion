//go:build testhooks

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (s *server) disconnectLiveSockets(w http.ResponseWriter, r *http.Request) {
	s.shutLiveSockets(w, r, core.HookDisconnectSockets)
}

func (s *server) rotateLiveSockets(w http.ResponseWriter, r *http.Request) {
	s.shutLiveSockets(w, r, core.HookRotateSockets)
}

func (s *server) shutLiveSockets(w http.ResponseWriter, r *http.Request, hook string) {
	s.RunTestHookEverywhere(w, r, core.TestHookCall{Hook: hook})
}
