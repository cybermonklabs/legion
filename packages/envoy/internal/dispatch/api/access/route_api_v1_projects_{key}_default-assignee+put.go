package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/projects/{key}/default-assignee",
	Caller:  routing.Caller{Kind: routing.CallerSettingsOrController},
	Sight:   routing.SightProjectSettings,
	Description: "Move a project's default assignee to another person {assignee} (the email of a person who has signed in): who an issue created without unassigned=true or an assignee, by nobody, under no parent or under a parent with nobody on it, goes to, and who a question with no recipient on an issue nobody holds reaches. A project always names a person, so an assignee that is absent, null or blank is 400 INVALID_PROJECT and the default cannot be cleared. Needs the settings scope, as every write of a setting does: a credential the deployment configured, the shared token or a pod's, holds none." +
		" The project default is the last step of the create chain. A question's recipient is its explicitly " +
		"named person; without one, it follows its issue's assignee or project default. A login that has never " +
		"signed in returns 400 ASSIGNEE_NOT_ALLOWED. An unknown project returns 404 NOT_FOUND. " +
		"A credential that holds the person scope is recorded as its person; any other credential that " +
		"proves no session names its session in the session query parameter. To provide the first default " +
		"assignee during project creation, an agent can use POST /api/v1/projects.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).putProjectDefaultAssignee(arg0, arg1)
	},
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.SuccessorIs(http.MethodPatch, "/projects/{key}"),
	WriteClass:  routing.ScopeProject,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: projectDefaultAssignee{}, Request: projectDefaultAssigneeInput{},
	},
})
