//go:build testhooks

package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

type writePauseState struct {
	Parked bool `json:"parked"`
}

func writePauseBody(parked bool) any { return writePauseState{Parked: parked} }

func (s *Server) armWritePause(w http.ResponseWriter, r *http.Request) {
	armPauseHook(s.Server, w, r, core.DocumentTestHooks.ArmWritePause)
}

func (s *Server) awaitWriteParked(w http.ResponseWriter, r *http.Request) {
	awaitPauseHook(s.Server, w, r, core.DocumentTestHooks.AwaitWriteParked, writePauseBody)
}

func (s *Server) releaseWritePause(w http.ResponseWriter, r *http.Request) {
	releasePauseHook(s.Server, w, r, core.DocumentTestHooks.ReleaseWritePause, writePauseBody)
}
