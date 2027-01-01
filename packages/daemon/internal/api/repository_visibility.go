package api

import "net/http"

type RepositoryVisibilityRequest struct {
	BootToken  string `json:"bootToken"`
	Generation uint64 `json:"generation"`
	Repository string `json:"repository"`
}

func (s *server) removedVisibilityRoute(w http.ResponseWriter, r *http.Request) {
	s.writeFailure(w, r, http.StatusGone, "ROUTE_REMOVED", "This route (POST /legion/v1/repositories/visibility) is removed: the leak guard keeps and asks for no visibility, and runs only the shared public leak check.")
}
