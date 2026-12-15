package api

import "net/http"

// removedRepositoryVisibility answers an older `legion gh`'s read of a repository's visibility,
// which this daemon no longer serves: the leak guard reads no destination's visibility of its own,
// and the shared check's own read is answered by the `legion gh` it runs (privateNameRulesRemovedContract).
// So the route reads no body, applies no fact and answers 410 ROUTE_REMOVED. An older guard reads
// any failure of this read as no shared answer and reads GitHub itself, as it did for a daemon
// that could not answer.
func (s *server) removedRepositoryVisibility(w http.ResponseWriter, r *http.Request) {
	s.writeFailure(w, r, http.StatusGone, "ROUTE_REMOVED", "This route is removed. The leak guard reads no repository's visibility through the daemon.")
}
