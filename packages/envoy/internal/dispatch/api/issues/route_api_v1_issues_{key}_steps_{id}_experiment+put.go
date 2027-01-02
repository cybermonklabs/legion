package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/issues/{key}/steps/{id}/experiment",
	Caller:  routing.Caller{Kind: routing.CallerLegionDaemon, Record: "a step record"},
	Sight:   routing.SightPath, FullMembersOnly: true,
	Description: "Write the experiment and the variant of a run's issue {actor, experiment, variant, task?, step?, kind?, role?, type?, agent?, session?, model?, set_model?, answers?, profile?, generation?, started_at?, ended_at?, result?, returned_to?, report?, repo?, pull_request?}: experiment is the experiment a draw put the issue in and variant the variant it drew there, each a name of 1 to 32 characters of a-z, 0-9 and -. The Legion daemon writes it under the id of the run, after the run's own write, with the fields PUT /api/v1/issues/{key}/steps/{id} takes but end_commit, which make the record where the run's start and end have not landed yet; each field the record does not hold yet is set and every field it holds is left, but returned_to, which only the write that sets the result sets, so the experiment and the variant are written once. " +
		"Only a daemon may write, as session legion-daemon:<PROJECT> using a broker token that proves that session and holds legion-status, even if the request changes nothing. If PROJECT is not the issue's project, the token must also name PROJECT. A token that proves another session than the actor names is 403 ACTOR_SESSION_MISMATCH, as is an agent token without the scope person that names a Legion daemon's session or another person's. Among writers that the route's earlier checks admit, Dispatch refuses an unauthorized writer with 403 STEP_WRITER. " +
		"Only a credential proving the same daemon session can add or change repo or pull_request on a run made by a proven daemon session (403 STEP_WRITER otherwise). " +
		stepEventText + " Answers 200 with the record as it stands after the write and its attempt. A body naming neither, one naming one alone, and a name outside its form are 400 STEP_INPUT naming the field; an id whose record is a run of another issue is 409 STEP_OTHER_ISSUE, and an issue Dispatch does not know 403 PROJECT_SCOPE: the writer's broker token names its project, and the write resolves to none.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).putIssueStepExperiment(arg0, arg1)
	},
	GoingExempt: goingWriteLegionRecord,
	Successor:   core.SuccessorIs(http.MethodPut, "/issues/{key}/steps/{id}/experiment"),
	WriteClass:  routing.ScopeProject,
	ID:          &routing.IDRoute{Reason: "a step record id: the uuid the Legion daemon derives for one run of one step"},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: model.StepRecord{}, Request: stepExperimentInput{},
	},
})
