package github

import (
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

type appInstallationResponse struct {
	Installed bool `json:"installed"`
}

func (s *Server) getAppInstallation(w http.ResponseWriter, r *http.Request) {
	owner, name, err := core.GithubRepoPath(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	installed, err := s.Deps.GitHub.Installed(r.Context(), owner, name)
	switch {
	case errors.Is(err, githubapp.ErrNoAppKey):
		core.WriteError(w, r, apicode.GitHubAppUnconfigured, err.Error())
	case errors.Is(err, githubapp.ErrInstallationSuspended):
		routing.WriteJSON(w, http.StatusOK, appInstallationResponse{Installed: false})
	case err != nil:
		core.WriteError(w, r, apicode.GitHubUnreadable, fmt.Sprintf("read the GitHub App's installation on %s/%s: %s", owner, name, core.GitHubReason(err)))
	default:
		routing.WriteJSON(w, http.StatusOK, appInstallationResponse{Installed: installed})
	}
}
