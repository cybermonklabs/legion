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
		s.log().WarnContext(r.Context(), "dispatch: GitHub could not be read for the App's installation on a repository",
			append([]any{"repository", owner + "/" + name}, refusalConversionFields(r, err, apicode.GitHubUnreadable.Name(), apicode.GitHubUnreadable.Status())...)...)
		writeError(w, r, apicode.GitHubUnreadable, fmt.Sprintf("GitHub could not be read for the GitHub App installation on %s/%s", owner, name))
	default:
		WriteJSON(w, http.StatusOK, appInstallationResponse{Installed: installed})
	}
}
