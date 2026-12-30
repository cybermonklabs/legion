//go:build testhooks

package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type forceCompactionInput struct {
	HoldMS int `json:"hold_ms,omitempty"`
}

func (s *server) armCompactionPause(w http.ResponseWriter, r *http.Request) {
	armPauseHook(s, w, r, core.DocumentTestHooks.ArmCompactionPause)
}

func (s *server) awaitCompactionParked(w http.ResponseWriter, r *http.Request) {
	awaitPauseHook(s, w, r, core.DocumentTestHooks.AwaitCompactionParked, writePauseBody)
}

func (s *server) releaseCompactionPause(w http.ResponseWriter, r *http.Request) {
	releasePauseHook(s, w, r, core.DocumentTestHooks.ReleaseCompactionPause, writePauseBody)
}

func (s *server) forceCompaction(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.RequireDocumentTestHooks(w, r)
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
		core.WriteDocumentTestHookError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, result)
}
