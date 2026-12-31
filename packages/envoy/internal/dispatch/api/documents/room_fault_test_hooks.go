//go:build testhooks

package documents

import (
	"errors"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
)

type roomFaultTestHooks interface {
	SetRoomFaults(settings roombus.FaultSettings) error
	RoomFaultState() roombus.FaultState
}

func (s *Server) requireRoomFaultTestHooks(w http.ResponseWriter, r *http.Request) (roomFaultTestHooks, bool) {
	hooks, ok := s.Deps.Docs.(roomFaultTestHooks)
	if !ok {
		core.WriteDocumentTestHookError(w, r, docs.ErrTestHooksOff)
	}
	return hooks, ok
}

func (s *Server) getRoomFaults(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.requireRoomFaultTestHooks(w, r)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, hooks.RoomFaultState())
}

func (s *Server) setRoomFaults(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.requireRoomFaultTestHooks(w, r)
	if !ok {
		return
	}
	var input roombus.FaultSettings
	if err := core.DecodeJSONTestHook(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	err := hooks.SetRoomFaults(input)
	switch {
	case errors.Is(err, docs.ErrTestHooksOff):
		core.WriteDocumentTestHookError(w, r, err)
	case err != nil:
		core.WriteError(w, r, apicode.InvalidBody, err.Error())
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
