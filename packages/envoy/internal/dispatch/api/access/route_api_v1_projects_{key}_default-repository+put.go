package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/projects/{key}/default-repository", Ended: routing.EndedV1,
	Caller:  routing.Caller{Kind: routing.CallerSettings},
	Sight:   routing.SightProjectSettings,
	Description: `Set or clear a project's default repository {repo}: "owner/name" sets it and null clears it. An issue of the project resolves to it when neither the issue nor an issue above it names a repository. A write of the value the project holds already changes nothing and appends no event; a change appends project.updated with the project row. A body without repo, or a repo that is not a repository GitHub could hold, is 400 INVALID_PROJECT, and an unknown project 404 PROJECT_NOT_FOUND. The default belongs to the deployment, so a project-scoped credential is refused it, the project this path names included. It needs the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).` +
		" A bearer request can name its session in actor. The server validates repo by the rule for an " +
		"issue's own repository. It stores the name in lowercase without .git. " +
		"The response is {project, repo}. repo is the current default, or " +
		"null if no default is set. 400 INVALID_PROJECT names repo when the request omits it or gives an " +
		"invalid GitHub repository name. An unknown project returns 404 PROJECT_NOT_FOUND. The default " +
		"belongs to the deployment. A project-scoped credential gets 403 OAUTH_SCOPE_REQUIRED even when " +
		"it names this project, since none holds the settings scope. Each project stores its own default repository. No server setting sets it. " +
		"The dashboard's Settings → Projects screen changes the same value.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).putProjectDefaultRepository(arg0, arg1)
	},
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.SuccessorIs(http.MethodPatch, "/projects/{key}"),
	WriteClass:  routing.ScopeDeployment,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: projectDefaultRepository{}, Request: ProjectDefaultRepositoryInput{},
	},
})
