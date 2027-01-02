package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/experiment", Caller: routing.Caller{Kind: routing.CallerLegionDaemon, Record: "a step record"}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, FullMembersOnly: true,
		Description: "Write the experiment and the variant of a run's issue, a bearer naming its session in actor: experiment is the experiment a " +
			"draw put the issue in and variant the variant it drew there, each a name of 1 to 32 characters of a-z, " +
			"0-9 and -. The Legion daemon writes it under the id of the run, after the run's own write, with the fields PUT " +
			"/api/v2/issues/{key}/steps/{id} takes, which make the record where the run's start and end have not " +
			"landed yet; each field the record does not hold yet is set and every field it holds is left, but " +
			"returned_to, which only the write that sets the result sets, so the experiment and the variant are " +
			"written once. The actor must be session legion-daemon:<PROJECT> of the issue's project, or session " +
			"legion-daemon:<P> of another project's daemon whose broker token holds legion-status, names P and proves that session (403 " +
			"STEP_WRITER otherwise, or " +
			"403 ACTOR_SESSION_MISMATCH where the token proves another session). Before the airlock a bearer caller names its own session, so a caller whose " +
			"credential proves no session and acts for no person, such as the shared token, can name the session of " +
			"the issue's project's daemon; a credential that acts for a person, a sign-in, a personal agent token or a " +
			"broker token that holds person, is refused whatever session it names, with 403 ACTOR_SESSION_MISMATCH " +
			"where an agent token without the scope person names a Legion daemon's session or another person's, and with " +
			"403 STEP_WRITER otherwise. A broker token that proves " +
			"the session of the issue's project's daemon writes only while it holds legion-status. " + stepEventText + " " +
			"Answers 200 the record as it stands after the write, " + stepRecordText + "; a body every field of " +
			"which the record holds as sent answers the record and writes nothing. A body naming neither, one naming " +
			"one alone, and a name outside its form are 400 STEP_INPUT naming the field, an id whose record is a run " +
			"of another issue 409 STEP_OTHER_ISSUE, and a write that names no identity to an id no record has 404 " +
			"STEP_NOT_FOUND; 404 ISSUE_NOT_FOUND for an issue that does not exist, once its rule admits the writer.",
		Handler:  (&Server{Server: s}).putIssueStepExperimentV2,
		Resource: "experiment", Kind: routing.KindSingleton,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: stepExperimentInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.StepRecord{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		IDs:         &routing.IDRoute{Reason: "a step record id: the uuid the Legion daemon derives for one run of one step"},
		Refusals:    stepWriteRefusals(),
		RefusalForm: routing.RefusalProblem,
	}
})
