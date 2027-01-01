//go:build testhooks

package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
)

func (s *Server) readTaskProgressWorker(w http.ResponseWriter, r *http.Request) {
	hooks, ok := documentkit.Of(s.Server).RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	state, err := hooks.ReadTaskProgressWorker()
	if err != nil {
		documentkit.WriteDocumentTestHookError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, state)
}

func (s *Server) pauseTaskProgressWorker(w http.ResponseWriter, r *http.Request) {
	hooks, ok := documentkit.Of(s.Server).RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	state, err := hooks.PauseTaskProgressWorker(r.Context())
	if err != nil {
		documentkit.WriteDocumentTestHookError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, state)
}

func (s *Server) resumeTaskProgressWorker(w http.ResponseWriter, r *http.Request) {
	hooks, ok := documentkit.Of(s.Server).RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	state, err := hooks.ResumeTaskProgressWorker()
	if err != nil {
		documentkit.WriteDocumentTestHookError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, state)
}
