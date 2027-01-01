package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/projects/{key}/proven-sessions",
	Caller:  routing.Caller{Kind: routing.CallerSettingsOrController},
	Sight:   routing.SightProjectSettings,
	Description: "Turn on the project's proven-sessions setting. A new project has the setting off. " +
		"Daemon role-holder publications always need session proof. With the setting on, setting a child to todo " +
		"as architect where the child-status rule applies, using the architect exception to file a child with no " +
		"priority under a P0 parent without the p0 scope, and recording a result with a role require proof of both the acting session and " +
		"the daemon that published its holder. Existing holders without proof stay listed but grant no authority. " +
		"Results recorded with the shared token have no role until a settings-scoped caller or the project's registered controller turns the setting off. " +
		"After every Dispatch replica runs this release, restart the project's Legion daemon with its own broker " +
		"token and wait for its boot publications to prove the holders of live claims before enabling the setting. " +
		"The route needs the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise). " +
		"A token scoped to another project that holds the scope turns it on too. " +
		"A bearer names its session in actor. A credential scoped to one project gets 403 PROJECT_SCOPE for an " +
		"unknown project or a private project it does not name. Other callers get 404 PROJECT_NOT_FOUND for an " +
		"unknown project. A change appends project.updated naming the writer; repeating the PUT does not. " +
		"Use dispatch config set proven-sessions true --project <KEY> for PUT or dispatch config unset " +
		"proven-sessions --project <KEY> for DELETE. " +
		"The answer is the project as GET /api/v1/projects lists it.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).putProjectProvenSessions(arg0, arg1)
	},
	GoingExempt: goingWriteProvenSessions,
	Successor:   core.SuccessorIs(http.MethodPatch, "/projects/{key}"),
	WriteClass:  routing.ScopeProject,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: model.Project{}, Request: core.ActorInput{}, OptionalRequest: true,
	},
})
