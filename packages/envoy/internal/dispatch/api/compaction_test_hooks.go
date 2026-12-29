package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type forceCompactionInput struct {
	HoldMS int `json:"hold_ms,omitempty"`
}

func (s *server) armCompactionPause(w http.ResponseWriter, r *http.Request) {
	armPauseHook(s, w, r, documentTestHooks.ArmCompactionPause)
}

func (s *server) awaitCompactionParked(w http.ResponseWriter, r *http.Request) {
	awaitPauseHook(s, w, r, documentTestHooks.AwaitCompactionParked, writePauseBody)
}

func (s *server) releaseCompactionPause(w http.ResponseWriter, r *http.Request) {
	releasePauseHook(s, w, r, documentTestHooks.ReleaseCompactionPause, writePauseBody)
}

func (s *server) forceCompaction(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.requireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	var input forceCompactionInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.HoldMS < 0 || input.HoldMS > 60000 {
		writeError(w, r, apicode.DurationInput, "hold_ms must be between 0 and 60000")
		return
	}
	result, err := hooks.ForceCompaction(r.Context(), r.PathValue("id"), time.Duration(input.HoldMS)*time.Millisecond)
	if err != nil {
		writeDocumentTestHookError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, result)
}
