package issues

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/rating", Caller: routing.Caller{Kind: routing.CallerLegionDaemon, Record: core.RecordStepRating}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, FullMembersOnly: true,
		Description: fmt.Sprintf("Write the rating of a retro's run, a bearer naming its session in actor: rating, %d to %d, is how well "+
			"the plan the issue ran fit its work in the view of the agent that did the retro, and rating_reason its "+
			"reason, not blank and at most %d characters counted as Unicode code points. The Legion daemon writes it under the id of the "+
			"retro's run, with the fields PUT /api/v2/issues/{key}/steps/{id} takes, which make the record where "+
			"the retro's start and end have not landed yet; each field the record does not hold yet is set and "+
			"every field it holds is left, but returned_to, which only the write that sets the result sets, so the "+
			"rating is written once and lands before or after the retro's end. The actor must be session "+
			"legion-daemon:<PROJECT> of the issue's project, or session legion-daemon:<P> of another project's daemon "+
			"whose broker token holds legion-status, names P and proves that session (403 STEP_WRITER otherwise, or "+
			"403 ACTOR_SESSION_MISMATCH where the token proves another session). To "+
			"write the rating and reason, a credential that proves no session and acts for no person, such as the "+
			"shared token, may name the issue project's daemon in actor. A credential that acts for a person, a "+
			"sign-in, a personal agent token or a broker token that holds person, is refused whatever session it "+
			"names, with 403 ACTOR_SESSION_MISMATCH where an agent token without the scope person names a Legion "+
			"daemon's session or another person's, and with 403 STEP_WRITER otherwise. A broker token that proves the session of the issue's project's daemon writes only "+
			"while it holds legion-status. Only a credential proving the same daemon session can add or change repo "+
			"or pull_request on a run made by a proven daemon session (403 STEP_WRITER otherwise). "+stepEventText+
			" Answers 200 the record as it stands "+
			"after the write, "+stepRecordText+"; a body every field of which the record holds as sent answers the "+
			"record and writes nothing. A rating or reason outside its form, and a record that is not a retro's, "+
			"are 400 STEP_INPUT naming the field, an id whose record is a run of another issue 409 "+
			"STEP_OTHER_ISSUE, and a write that names no identity to an id no record has 404 STEP_NOT_FOUND; 404 "+
			"ISSUE_NOT_FOUND for an issue that does not exist, once its rule admits the writer.",
			contracts.PlanRatingLeast, contracts.PlanRatingMost, contracts.PlanReasonMax),
		Handler:  (&Server{Server: s}).putIssueStepRatingV2,
		Resource: "rating", Kind: routing.KindSingleton,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: stepRatingInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.StepRecord{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		IDs:         &routing.IDRoute{Reason: "a step record id: the uuid the Legion daemon derives for the run of a retro"},
		Refusals:    stepWriteRefusals(),
		RefusalForm: routing.RefusalProblem,
	}
})
