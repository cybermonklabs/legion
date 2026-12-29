package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
)

type roomFaultTestHooks interface {
	SetRoomFaults(settings roombus.FaultSettings) error
	RoomFaultState() roombus.FaultState
}

func (s *server) requireRoomFaultTestHooks(w http.ResponseWriter, r *http.Request) (roomFaultTestHooks, bool) {
	hooks, ok := s.deps.Docs.(roomFaultTestHooks)
	if !ok {
		writeDocumentTestHookError(w, r, docs.ErrTestHooksOff)
	}
	return hooks, ok
}

func (s *server) getRoomFaults(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.requireRoomFaultTestHooks(w, r)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, hooks.RoomFaultState())
}

func (s *server) setRoomFaults(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.requireRoomFaultTestHooks(w, r)
	if !ok {
		return
	}
	var input roombus.FaultSettings
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	err := hooks.SetRoomFaults(input)
	switch {
	case errors.Is(err, docs.ErrTestHooksOff):
		writeDocumentTestHookError(w, r, err)
	case err != nil:
		writeError(w, r, apicode.InvalidBody, err.Error())
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
