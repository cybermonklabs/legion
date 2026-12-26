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
	ctx, pool, viewer, err := s.beginItemRead(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer pool.Rollback(ctx)
	tail, err := delivery.ReadWindowTailIn(ctx, pool, repo, s.deps.MergeWindowQueueCaps, s.clock().Now())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var numbers []int
	for _, entry := range tail.Building {
		numbers = append(numbers, entry.Number)
	}
	for _, entry := range tail.Remove {
		numbers = append(numbers, entry.Number)
	}
	visible, err := s.readMergeBotVisibility(ctx, pool, viewer, repo, numbers)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	visible.tail(&tail)
	WriteJSON(w, http.StatusOK, tail)
}
