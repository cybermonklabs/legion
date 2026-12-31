package delivery

import (
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) getMergeWindowTail(w http.ResponseWriter, r *http.Request) {
	repo := strings.ToLower(r.PathValue("owner") + "/" + r.PathValue("name"))
	if !slices.Contains(s.Deps.MergeWindowRepos, repo) {
		core.WriteError(w, r, apicode.NotFound, repo+" is not a repository the merge window serves in this process")
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	tail, err := delivery.ReadWindowTail(r.Context(), pool, repo, s.Deps.MergeWindowQueueCaps, s.Clock().Now())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, tail)
}
