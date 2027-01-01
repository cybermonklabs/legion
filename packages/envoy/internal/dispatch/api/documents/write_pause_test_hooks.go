//go:build testhooks

package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
)

type writePauseState struct {
	Parked bool `json:"parked"`
}

func writePauseBody(parked bool) any { return writePauseState{Parked: parked} }

func (s *Server) armWritePause(w http.ResponseWriter, r *http.Request) {
	armPauseHook(s.Server, w, r, documentkit.DocumentTestHooks.ArmWritePause)
}

func (s *Server) awaitWriteParked(w http.ResponseWriter, r *http.Request) {
	awaitPauseHook(s.Server, w, r, documentkit.DocumentTestHooks.AwaitWriteParked, writePauseBody)
}

func (s *Server) releaseWritePause(w http.ResponseWriter, r *http.Request) {
	releasePauseHook(s.Server, w, r, documentkit.DocumentTestHooks.ReleaseWritePause, writePauseBody)
}
