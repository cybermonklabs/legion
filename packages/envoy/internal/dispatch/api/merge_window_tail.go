package api

import (
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func (s *server) getMergeWindowTail(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	repo := strings.ToLower(r.PathValue("owner") + "/" + r.PathValue("name"))
	if !slices.Contains(s.deps.MergeWindowRepos, repo) {
		writeError(w, r, apicode.NotFound, repo+" is not a repository the merge window serves in this process")
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tail, err := delivery.ReadWindowTail(r.Context(), pool, repo, s.deps.MergeWindowQueueCaps, s.clock().Now())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	viewer, err := s.callerViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	visible, err := readMergeBotVisibility(r.Context(), pool, viewer, repo)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	visible.tail(&tail)
	WriteJSON(w, http.StatusOK, tail)
}
