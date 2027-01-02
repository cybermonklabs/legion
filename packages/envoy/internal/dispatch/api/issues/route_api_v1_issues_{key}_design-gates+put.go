package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/issues/{key}/design-gates",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath, FullMembersOnly: true,
	OwnerRules:  []ownerrule.Rule{store.OwnerRunsTaskWorkflow},
	Description: "Publish the documents this issue's design-gate steps record {gates}: each entry {step, artifact_id, holds}, step one of criteria and spec, artifact_id the document that step's gate recorded, and holds whether the deployment's gate holds the issue's tree on that step, or [] for an issue whose gates record none. An entry without holds, or with holds null, is stored as null, which the superseded_approval advice answers by the project's gated_steps. The Legion daemon of the issue's own project alone writes it, on its own broker token that names the project and holds legion-status, and replaces the issue's whole set, appending no issue event and notifying nobody whether the set changed or not, except one workflow.task.changed event of the issue for each task slot whose readiness the write moved: a change of the documents the issue's task approval rests on moves the readiness of each task that produces work and of the generated merger and retro checks of those that merge separately, and the daemon reads an issue again only on an event of it. Answers 200 {issue, gates} with the stored set in step order. An entry of the retired step decisions, which a daemon of the release before still publishes, is taken and dropped, so the issue's stored row of that step goes with the set it replaces. A body without gates, a step that is none of these, a step named twice, and an artifact_id that is empty are each 400 INVALID_ISSUE; an issue Dispatch does not know is 404 ISSUE_NOT_FOUND. Any other caller is refused with 403, STEP_WRITER where no other rule refuses it first, and nothing is written.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).putIssueDesignGates(arg0, arg1)
	},
	GoingExempt: goingWriteLegionRecord,
	Successor:   core.SuccessorIs(http.MethodPatch, "/issues/{key}"),
	WriteClass:  routing.ScopeProject,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: issueDesignGates{}, Request: IssueDesignGatesInput{},
	},
})
