package github

import (
	"errors"
	"fmt"
	"net/http"

	githubwire "github.com/cybermonklabs/legion/packages/envoy/dispatchwire/github"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/reponame"
)

func (s *Server) getAppInstallation(w http.ResponseWriter, r *http.Request) {
	owner, name, err := reponame.Path(r.PathValue("owner"), r.PathValue("repo"))
	if err != nil {
		s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidRepository, "%v", err))
		return
	}
	installed, err := s.Deps.GitHub.Installed(r.Context(), owner, name)
	switch {
	case errors.Is(err, githubapp.ErrNoAppKey):
		core.WriteError(w, r, apicode.GitHubAppUnconfigured, err.Error())
	case errors.Is(err, githubapp.ErrInstallationSuspended):
		routing.WriteJSON(w, http.StatusOK, githubwire.AppInstallationResponse{Installed: false})
	case err != nil:
		s.Log().WarnContext(r.Context(), "dispatch: GitHub could not be read for the App's installation on a repository",
			append([]any{"repository", owner + "/" + name}, core.RefusalConversionFields(r, err, apicode.GitHubUnreadable.Name(), apicode.GitHubUnreadable.Status())...)...)
		core.WriteError(w, r, apicode.GitHubUnreadable, fmt.Sprintf("GitHub could not be read for the GitHub App installation on %s/%s", owner, name))
	default:
		routing.WriteJSON(w, http.StatusOK, githubwire.AppInstallationResponse{Installed: installed})
	}
}
