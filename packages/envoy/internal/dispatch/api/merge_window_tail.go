package api

import (
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// getMergeWindowTail answers the one removal of the tail of a repository's merge queue that comes
// when a queue cap first applies to it, the plan `envoy-dispatch merge-window-tail` prints, from
// the one read both make (delivery.ReadWindowTail) at the repository's effective cap from
// Deps.MergeWindowQueueCaps and the recorded base-branch required checks, and at Clock's now.
// The effective cap is 0 unless those checks require merge-window.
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
	// Match the GitHub proxy's repository gate, on the request pool under its viewer.
	// An all-public viewer needs no extra read. The queue read below opens its request-role
	// repeatable-read transaction; neither the configured cap nor any queue reaches a hidden repo.
	if viewer, ok := store.ViewerFrom(r.Context()); !ok || !viewer.SeesEveryProject() {
		var visible bool
		if err := pool.QueryRow(r.Context(), `select dispatch_repo_visible($1)`, repo).Scan(&visible); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if !visible {
			writeError(w, r, apicode.NotFound, repo+" is not a repository the merge window serves in this process")
			return
		}
	}
	tail, err := delivery.ReadWindowTail(r.Context(), pool, repo, s.deps.MergeWindowQueueCaps, s.clock().Now())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, tail)
}
