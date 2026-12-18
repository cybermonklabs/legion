package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/projects/{key}/default-repository",
	Auth:    authAny,
	Description: `Set or clear a project's default repository {repo}: "owner/name" sets it and null clears it. An issue of the project resolves to it when neither the issue nor an issue above it names a repository. A set also reads, through Dispatch's GitHub App, GitHub's ids of the repository and of its owner, and records them, which the results route holds a CI job's GitHub Actions token to; a set of the value the project holds already records them too, so it records them by hand for a project that holds none, and otherwise changes nothing and appends no event. Where that read fails, the default is set all the same: a set of the value the project holds already keeps the ids it recorded, and a change or a clear deletes them, so Dispatch's fill reads them again at its next pass. A set while GitHub answers records them in place of a refusal the fill recorded. A change appends project.updated with the project row. A body without repo, or a repo that is not a repository GitHub could hold, is 400 INVALID_PROJECT, and an unknown project 404 PROJECT_NOT_FOUND. The default belongs to the deployment, so a project-scoped credential is refused it, the project this path names included. It declares no personal scope: the credential the deployment configured writes it, and so does a person.` +
		" A bearer request can name its session in actor. The server validates repo by the rule for an " +
		"issue's own repository. It stores the name in lowercase without .git. " +
		"The response is {project, repo}. repo is the current default, or " +
		"null if no default is set. 400 INVALID_PROJECT names repo when the request omits it or gives an " +
		"invalid GitHub repository name. An unknown project returns 404 PROJECT_NOT_FOUND. The default " +
		"belongs to the deployment. A project-scoped credential gets 403 PROJECT_SCOPE_DEPLOYMENT even when " +
		"it names this project. Each project stores its own default repository. No server setting sets it. " +
		"The dashboard's Settings → Projects screen changes the same value.",
	Handler:   (*server).putProjectDefaultRepository,
	Successor: successorIs(http.MethodPatch, "/projects/{key}"),
	// Which repository a project's issues resolve to when they name none: addressed under the
	// project it serves, and not belonging to it. Choosing the repository of every issue of a
	// project that names none is the deployment's write, so a credential that names one project
	// is refused it by name, the project its path names included.
	WriteClass: scopeDeployment,
	Shape: routeShape{
		Status: http.StatusOK, Response: projectDefaultRepository{}, Request: projectDefaultRepositoryInput{},
	},
})
