package issues

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/issues/{key}/steps/{id}/rating",
	Caller:  routing.Caller{Kind: routing.CallerLegionDaemon, Record: core.RecordStepRating},
	Sight:   routing.SightPath, FullMembersOnly: true,
	Description: fmt.Sprintf("Write the rating of a retro's run {actor, rating, rating_reason, task?, step?, kind?, role?, type?, agent?, session?, model?, set_model?, answers?, profile?, generation?, started_at?, ended_at?, result?, returned_to?, report?, repo?, pull_request?}: rating, %d to %d, is how well the plan the issue ran fit its work in the view of the agent that did the retro, and rating_reason its reason, not blank and at most %d characters counted as Unicode code points. The Legion daemon writes it under the id of the retro's run, with the fields PUT /api/v1/issues/{key}/steps/{id} takes but end_commit, which make the record where the retro's start and end have not landed yet; each field the record does not hold yet is set and every field it holds is left, but returned_to, which only the write that sets the result sets, so the rating is written once and lands before or after the retro's end. "+
		"The actor must be session legion-daemon:<PROJECT> of the issue's project, or session legion-daemon:<P> of another project's daemon whose broker token holds legion-status, names P and proves that session (403 STEP_WRITER otherwise, or 403 ACTOR_SESSION_MISMATCH where the token proves another session). To write the rating and reason, a credential that proves no session and acts for no person, such as the shared token, may name the issue project's daemon in actor. A credential that acts for a person, a sign-in, a personal agent token or a broker token that holds person, is refused whatever session it names, with 403 ACTOR_SESSION_MISMATCH where an agent token without the scope person names a Legion daemon's session or another person's, and with 403 STEP_WRITER otherwise. A broker token that proves the session of the issue's project's daemon writes only while it holds legion-status. "+
		"Only a credential proving the same daemon session can add or change repo or pull_request on a run made by a proven daemon session (403 STEP_WRITER otherwise). "+
		stepEventText+" Answers 200 with the record as it stands after the write and its attempt. A rating or reason left out or outside its form, and a record that is not a retro's, are 400 STEP_INPUT naming the field; an id whose record is a run of another issue is 409 STEP_OTHER_ISSUE, and an issue Dispatch does not know 404 ISSUE_NOT_FOUND, once its rule admits the writer.", contracts.PlanRatingLeast, contracts.PlanRatingMost, contracts.PlanReasonMax),
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).putIssueStepRating(arg0, arg1)
	},
	GoingExempt: goingWriteLegionRecord,
	Successor:   core.SuccessorIs(http.MethodPut, "/issues/{key}/steps/{id}/rating"),
	WriteClass:  routing.ScopeProject,
	ID:          &routing.IDRoute{Reason: "a step record id: the uuid the Legion daemon derives for the run of a retro"},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: model.StepRecord{}, Request: stepRatingInput{},
	},
})
