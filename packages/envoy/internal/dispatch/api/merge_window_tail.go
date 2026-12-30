package api

import (
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func (s *server) getMergeWindowTail(w http.ResponseWriter, r *http.Request) {
	repo := strings.ToLower(r.PathValue("owner") + "/" + r.PathValue("name"))
	if !slices.Contains(s.Deps.MergeWindowRepos, repo) {
		core.WriteError(w, r, apicode.NotFound, repo+" is not a repository the merge window serves in this process")
		return
	}
	ctx, pool, viewer, err := s.BeginItemRead(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer pool.Rollback(ctx)
	open, err := s.readMergeBotRepositoryVisible(ctx, pool, viewer, repo)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !open {
		core.WriteError(w, r, apicode.NotFound, repo+" is not a repository the merge window serves in this process")
		return
	}
	queue, err := delivery.ReadWindowQueue(ctx, pool, repo)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	now := s.Clock().Now()
	tail, err := delivery.ReadWindowTailOf(ctx, pool, repo, queue, s.Deps.MergeWindowQueueCaps, now)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	numbers := make([]int, 0, len(queue.Entries))
	for _, entry := range queue.Entries {
		numbers = append(numbers, entry.Number)
	}
	visible, err := s.readMergeBotVisibility(ctx, pool, viewer, repo, numbers)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if slices.ContainsFunc(queue.Entries, func(entry mergewindow.QueueEntry) bool { return visible.hidden(entry.Number) }) {
		tail, err = delivery.ReadWindowTailOf(ctx, pool, repo, delivery.WindowQueue{}, s.Deps.MergeWindowQueueCaps, now)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	core.WriteJSON(w, http.StatusOK, tail)
}
