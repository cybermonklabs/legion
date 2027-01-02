package issues

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchops/earlierwork"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/issues/{key}/steps/{id}",
	Caller:  routing.Caller{Kind: routing.CallerStepWriter, Record: "a step record"},
	Sight:   routing.SightPath, FullMembersOnly: true,
	Description: fmt.Sprintf("Write one run of one step of the issue's workflow {actor, task?, step?, kind?, role?, type?, agent?, session?, model?, set_model?, answers?, profile?, generation?, started_at?, ended_at?, result?, returned_to?, report?, repo?, pull_request?, end_commit?}: the Legion daemon writes it at the run's start and at its end under one id, the uuid it derives for the run. Each field the record does not hold yet is set and every field it holds is left, but returned_to, which only the write that sets the result sets, so a start and an end land in either order and a write sent again changes nothing; a field left out or null states nothing, and so does an empty text, while returned_to 0 names place 0, the retro's. The first write of a run names its task, step, kind, role and generation. set_model names the model the role set its agent to. answers lists each model that answered the agent's calls during the run, each {model, calls}. It holds at most %d entries, each model once with 1 call or more, or the write is 400 STEP_INPUT. answers [] states a run whose agent made no call. profile names the role profile the launch of the run's agent ran (Legion's legacy or rebuilt), in the form of an agent's text. repo and pull_request name the pull request the run worked on, its repository as owner/name and its number from 1, stated together or not at all, or the write is 400 STEP_INPUT. end_commit is the head an acceptance a person records accepts ("+commitid.Words+"), which it names here; the daemon's write takes none, and PUT /issues/{key}/steps/{id}/commit-set sets a run's commits. The actor must be session legion-daemon:<PROJECT> of the issue's project, or session legion-daemon:<P> of another project's daemon whose broker token holds legion-status, names P and proves that session (403 STEP_WRITER otherwise, or 403 ACTOR_SESSION_MISMATCH where the token proves another session). A bearer caller names its own session, so a caller whose credential proves no session and acts for no person, such as the shared token, can name the session of the issue's project's daemon. "+earlierwork.StepAssigneeText+"A broker token that proves the session of the issue's project's daemon writes only while it holds legion-status. "+earlierwork.StepEventText+" Answers 200 with the record as it stands after the write and its attempt. A value outside its form is 400 STEP_INPUT naming the field, an id whose record is a run of another issue 409 STEP_OTHER_ISSUE, and an issue Dispatch does not know 404 ISSUE_NOT_FOUND.", contracts.StepAnswersMax),
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).putIssueStep(arg0, arg1)
	},
	GoingExempt: goingWriteLegionRecord,
	Successor:   core.SuccessorIs(http.MethodPut, "/issues/{key}/steps/{id}"),
	WriteClass:  routing.ScopeProject,
	ID:          &routing.IDRoute{Reason: "a step record id: the uuid the Legion daemon derives for one run of one step"},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: model.StepRecord{}, Request: earlierwork.StepWriteInput{},
	},
})
