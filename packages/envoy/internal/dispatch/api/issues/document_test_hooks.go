//go:build testhooks

package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) readTaskProgressWorker(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	state, err := hooks.ReadTaskProgressWorker()
	if err != nil {
		core.WriteDocumentTestHookError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, state)
}

func (s *Server) pauseTaskProgressWorker(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	state, err := hooks.PauseTaskProgressWorker(r.Context())
	if err != nil {
		core.WriteDocumentTestHookError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, state)
}

func (s *Server) resumeTaskProgressWorker(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	state, err := hooks.ResumeTaskProgressWorker()
	if err != nil {
		core.WriteDocumentTestHookError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, state)
}
