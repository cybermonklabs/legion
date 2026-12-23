package api

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

type appInstallationResponse struct {
	Installed bool `json:"installed"`
}

func (s *server) getAppInstallation(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	owner, name, err := githubRepoPath(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	installed, err := s.deps.GitHub.Installed(r.Context(), owner, name)
	switch {
	case errors.Is(err, githubapp.ErrNoAppKey):
		writeError(w, r, apicode.GitHubAppUnconfigured, err.Error())
	case errors.Is(err, githubapp.ErrInstallationSuspended):
		WriteJSON(w, http.StatusOK, appInstallationResponse{Installed: false})
	case err != nil:
		slog.Warn("dispatch: GitHub could not be read for the App's installation on a repository",
			append([]any{"repository", owner + "/" + name}, apirefusal.LogFields(err)...)...)
		writeError(w, r, apicode.GitHubUnreadable, fmt.Sprintf("GitHub could not be read for the GitHub App installation on %s/%s", owner, name))
	default:
		WriteJSON(w, http.StatusOK, appInstallationResponse{Installed: installed})
	}
}

func githubRepoPath(r *http.Request) (owner, name string, err error) {
	owner, name, err = parseSourceRepo(r.PathValue("owner") + "/" + r.PathValue("repo"))
	if err != nil {
		return "", "", errorf(apicode.InvalidRepository, `the path must name a repository "owner/name" (got %q)`,
			r.PathValue("owner")+"/"+r.PathValue("repo"))
	}
	return owner, name, nil
}
