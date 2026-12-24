package api

import (
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	runtimehandle "github.com/sjawhar/legion/daemon/internal/runtime/handle"
)

func (s *server) runtimeHandleRoute(w http.ResponseWriter, r *http.Request) {
	handle := r.PathValue("handle")
	if !runtimehandle.ValidKey(handle) {
		s.writeFailure(w, r, http.StatusNotFound, "RUNTIME_HANDLE_NOT_FOUND", "a runtime handle is rh_ and a UUID, so "+handle+" names none")
		return
	}
	if s.dispatch == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "DISPATCH_UNAVAILABLE", "Dispatch is unavailable")
		return
	}
	work, err := s.dispatch.RuntimeHandle(r.Context(), handle)
	switch {
	case dispatch.Missing(err):
		s.writeFailure(w, r, http.StatusNotFound, "RUNTIME_HANDLE_NOT_FOUND", "Dispatch has no runtime handle "+handle)
	case err != nil:
		s.refuseFailedRead(w, r, &readFailure{what: "runtime handle " + handle, err: err})
	default:
		s.writeAnswer(w, r, AnswerRuntimeHandle, http.StatusOK, work)
	}
}
