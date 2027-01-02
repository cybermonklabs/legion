package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/projects/{key}/gated-steps",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightProjectSettings, FullMembersOnly: true,
	Description: "Publish the design-gate steps the Legion deployment that serves this project gates {steps}: a list of criteria and spec, in the order it gates them, or [] for a deployment that gates none. The project's Legion daemon writes it at every boot, on its own broker token that names the project and holds legion-status: a publish by any other caller is refused, with 403 STEP_WRITER where no other rule refuses it first, and writes nothing. A publish of the list the row already holds changes nothing and appends no event. The retired step decisions is taken and stored nowhere: the list is stored without it, and a list of decisions alone is stored as [spec]. A body without steps, or one naming anything else, is 400 INVALID_PROJECT, and an unknown project 404 PROJECT_NOT_FOUND.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).putProjectGatedSteps(arg0, arg1)
	},
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.SuccessorIs(http.MethodPatch, "/projects/{key}"),
	WriteClass:  routing.ScopeProject,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: projectGatedSteps{}, Request: projectGatedStepsInput{},
	},
})
