package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
	if s.deps.GitHub == nil {
		writeError(w, r, apicode.GitHubAppUnconfigured, githubapp.ErrNoAppKey.Error())
		return
	}
	viewer, err := s.callerViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	hidden, held, err := s.deps.repositoryGateForViewer(r.Context(), viewer, owner+"/"+name)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var installed bool
	switch {
	case hidden:
		if limited := s.deps.GitHub.HeldLimit(r.Context()); limited != nil {
			err = limited
		}
	case held:
		installed, err = s.deps.GitHub.Installed(githubapp.HoldToRepository(r.Context(), owner, name), owner, name)
	default:
		installed, err = s.deps.GitHub.Installed(r.Context(), owner, name)
	}
	switch {
	case errors.Is(err, githubapp.ErrInstallationSuspended):
		WriteJSON(w, http.StatusOK, appInstallationResponse{Installed: false})
	case err != nil:
		writeError(w, r, apicode.GitHubUnreadable, fmt.Sprintf("read the GitHub App's installation on %s/%s: %s", owner, name, gitHubReason(err)))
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
