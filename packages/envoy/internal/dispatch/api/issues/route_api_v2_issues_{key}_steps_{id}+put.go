package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}", Caller: routing.Caller{Kind: routing.CallerStepWriter, Record: "a step record"}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, FullMembersOnly: true,
		Description: "Write one run of one step of the issue's workflow: the Legion daemon writes it at the run's start and at its " +
			"end under one id, the uuid it derives for the run. Each field the record does not hold yet is set and " +
			"every field it holds is left, but returned_to, which only the write that sets the result sets, so a start and an end land in " +
			"either order; a field left out or null states nothing, and so does an empty text, while returned_to 0 " +
			"names place 0, the retro's. The first write of a run names its task, step, kind, role and generation. " +
			"The daemon can project a positive start_ordinal so reports can identify the current run before it binds. " +
			"repo and pull_request name the pull request the run worked on, its repository as owner/name and its " +
			"number from 1, stated together or not at all. end_commit is the head an acceptance a " +
			"person records accepts, which it names here; the daemon's write takes none, and the commits write " +
			"sets a run's commits. " +
			"A daemon writes as session legion-daemon:<PROJECT> using a broker token that proves that session and holds " +
			"legion-status, even if the request changes nothing. If PROJECT is not the issue's project, the token must " +
			"also name PROJECT. " +
			"A token that proves another session than the actor names is 403 ACTOR_SESSION_MISMATCH. " +
			"Among writers that the route's earlier checks admit, Dispatch refuses an unauthorized writer with 403 STEP_WRITER. Only a credential proving " +
			"the same daemon session can add or change repo or pull_request on a run made by a proven daemon session " +
			"(403 STEP_WRITER otherwise). " + stepAssigneeText +
			stepEventText + " Answers 200 the " +
			"record as it stands after the write, " + stepRecordText + "; a body every field of which the record " +
			"holds as sent answers the record and writes nothing. A value outside its form is 400 STEP_INPUT naming " +
			"the field, an id whose record is a run of another issue 409 STEP_OTHER_ISSUE, and a write that names no " +
			"identity to an id no record has 404 STEP_NOT_FOUND; 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:                (&Server{Server: s}).putIssueStepV2,
		AuthorizeStoredSuccess: (&Server{Server: s}).authorizeStoredStep,
		Resource:               "steps", Kind: routing.KindItem, Key: "{id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: stepWriteInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.StepRecord{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		IDs:         &routing.IDRoute{Reason: "a step record id: the uuid the Legion daemon derives for one run of one step"},
		Refusals:    stepWriteRefusals(daemonRecordProofRefusal),
		RefusalForm: routing.RefusalProblem,
	}
})
