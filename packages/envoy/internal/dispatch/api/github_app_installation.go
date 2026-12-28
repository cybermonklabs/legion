package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/reponame"
)

type appInstallationResponse struct {
	Installed bool `json:"installed"`
}

func (s *server) getAppInstallation(w http.ResponseWriter, r *http.Request) {
	owner, name, err := reponame.Path(r.PathValue("owner"), r.PathValue("repo"))
	if err != nil {
		s.writeHandlerError(w, r, errorf(apicode.InvalidRepository, "%v", err))
		return
	}
	installed, err := s.deps.GitHub.Installed(r.Context(), owner, name)
	switch {
	case errors.Is(err, githubapp.ErrNoAppKey):
		writeError(w, r, apicode.GitHubAppUnconfigured, err.Error())
	case errors.Is(err, githubapp.ErrInstallationSuspended):
		WriteJSON(w, http.StatusOK, appInstallationResponse{Installed: false})
	case err != nil:
		writeError(w, r, apicode.GitHubUnreadable, fmt.Sprintf("read the GitHub App's installation on %s/%s: %s", owner, name, githubapp.Reason(err)))
	default:
		WriteJSON(w, http.StatusOK, appInstallationResponse{Installed: installed})
	}
}
