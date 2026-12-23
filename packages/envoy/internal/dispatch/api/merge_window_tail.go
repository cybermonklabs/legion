package api

import (
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// getMergeWindowTail answers the one removal of the tail of a repository's merge queue that comes
// when a queue cap first applies to it, the plan `envoy-dispatch merge-window-tail` prints, from
// the one read both make (delivery.ReadWindowTail) at the repository's effective cap from
// Deps.MergeWindowQueueCaps and the recorded base-branch required checks, and at Clock's now.
// The effective cap is 0 when those checks require neither merge-window nor Legion merge order.
// A plan that lists nothing is still a 200, its refused saying why.
// A repository the window does not serve in this process
// (Deps.MergeWindowRepos) is 404 NOT_FOUND, naming it, and reads nothing. It writes nothing.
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
	WriteJSON(w, http.StatusOK, tail)
}
