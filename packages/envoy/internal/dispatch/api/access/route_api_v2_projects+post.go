package access

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/projects", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Description: fmt.Sprintf("Create a project, a bearer naming its session in "+
			"actor. Every project names a default assignee, %s. default_assignee is the email of a person who has "+
			"signed in, and a call that names none takes the person creating the project, else the person its "+
			"credential acts for. The default assignee becomes the project's owner, so it must be a full member who "+
			"has signed in: a login nobody has signed in with and a restricted member are both 400 ASSIGNEE_NOT_ALLOWED, "+
			"with one message that names nobody. A credential that "+
			"acts for nobody and names no default_assignee, a key that is not a project key, an empty name, a name "+
			"holding a control character or a bidi embedding, override or isolate, or a name with no visible "+
			"character is 400 INVALID_PROJECT; a name over %d characters is 400 CAP_EXCEEDED; a key that already "+
			"exists is 409 "+
			"PROJECT_EXISTS. A repeat under the same Idempotency-Key is 404 PROJECT_NOT_FOUND once its caller no longer "+
			"sees the project. A credential scoped to one project is refused, since a project belongs to the deployment. "+
			"Answers 201 the project as GET /api/v2/projects lists it, with the default_assignee the create stored, "+
			"and appends project.created.",
			projectDefaultAssigneeText, contracts.ProjectNameMax),
		Going:    goingapi.Declared{Row: "Create a project", Words: map[string]string{"default_assignee": "default assignee", "key": "key"}, Own: goingapi.OwnAccess, Example: "start a new project named Billing with key BILL"},
		Handler:  (&Server{Server: s}).createProjectV2,
		Resource: "projects", Kind: routing.KindCollection, Key: "{key}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: CreateProjectInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: projectV2{}},
		Scope: routing.ScopeDeployment,
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.ProjectInputRefusal, defaultAssigneeRefusal,
			core.ValuePastBoundRefusal, projectKeyHeldRefusal, core.ProjectMissingRefusal},
		RefusalForm: routing.RefusalProblem,
	}
})
