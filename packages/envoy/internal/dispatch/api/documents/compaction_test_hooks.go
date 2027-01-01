//go:build testhooks

package documents

import (
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

type forceCompactionInput struct {
	HoldMS int `json:"hold_ms,omitempty"`
}

func (s *Server) armCompactionPause(w http.ResponseWriter, r *http.Request) {
	armPauseHook(s.Server, w, r, documentkit.DocumentTestHooks.ArmCompactionPause)
}

func (s *Server) awaitCompactionParked(w http.ResponseWriter, r *http.Request) {
	awaitPauseHook(s.Server, w, r, documentkit.DocumentTestHooks.AwaitCompactionParked, writePauseBody)
}

func (s *Server) releaseCompactionPause(w http.ResponseWriter, r *http.Request) {
	releasePauseHook(s.Server, w, r, documentkit.DocumentTestHooks.ReleaseCompactionPause, writePauseBody)
}

func (s *Server) forceCompaction(w http.ResponseWriter, r *http.Request) {
	hooks, ok := documentkit.Of(s.Server).RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	var input forceCompactionInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if input.HoldMS < 0 || input.HoldMS > 60000 {
		core.WriteError(w, r, apicode.DurationInput, "hold_ms must be between 0 and 60000")
		return
	}
	result, err := hooks.ForceCompaction(r.Context(), r.PathValue("id"), time.Duration(input.HoldMS)*time.Millisecond)
	if err != nil {
		documentkit.WriteDocumentTestHookError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, result)
}
