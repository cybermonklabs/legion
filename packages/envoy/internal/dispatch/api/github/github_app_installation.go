package github

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/dispatchops/repositories"
	githubwire "github.com/sjawhar/envoy/dispatchwire/github"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/reponame"
)

// RepositoryOperations binds the calls about a repository to handlers that run on the server that server
// answers.
func RepositoryOperations(server func() *core.Server) []routing.Binding {
	return []routing.Binding{
		routing.Bind(repositories.Read, func(ctx context.Context, in *repositories.ReadInput) (*repositories.Answer, error) {
			answer, err := Of(server()).appInstallation(ctx, in.Owner, in.Repo)
			if err != nil {
				return nil, err
			}
			return &repositories.Answer{Body: answer}, nil
		}, routing.Hooks{}),
	}
}

func (s *Server) getAppInstallation(w http.ResponseWriter, r *http.Request) {
	answer, err := s.appInstallation(r.Context(), r.PathValue("owner"), r.PathValue("repo"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) appInstallation(ctx context.Context, owner, repo string) (githubwire.AppInstallationResponse, error) {
	owner, name, err := reponame.Path(owner, repo)
	if err != nil {
		return githubwire.AppInstallationResponse{}, core.Errorf(apicode.InvalidRepository, "%v", err)
	}
	installed, err := s.Deps.GitHub.Installed(ctx, owner, name)
	switch {
	case errors.Is(err, githubapp.ErrNoAppKey):
		return githubwire.AppInstallationResponse{}, core.Errorf(apicode.GitHubAppUnconfigured, "%v", err)
	case errors.Is(err, githubapp.ErrInstallationSuspended):
		return githubwire.AppInstallationResponse{}, nil
	case err != nil:
		refusal := core.Errorf(apicode.GitHubUnreadable, "GitHub could not be read for the GitHub App installation on %s/%s", owner, name)
		s.Log().WarnContext(ctx, "dispatch: GitHub could not be read for the App's installation on a repository",
			append([]any{"repository", owner + "/" + name, "code", refusal.Code.Name(), "status", refusal.Code.Status(), "operation", core.RouteName(ctx)},
				apirefusal.LogFields(err)...)...)
		return githubwire.AppInstallationResponse{}, refusal
	}
	return githubwire.AppInstallationResponse{Installed: installed}, nil
}
