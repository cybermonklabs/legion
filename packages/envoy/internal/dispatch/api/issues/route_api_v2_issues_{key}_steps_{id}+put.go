package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}", Caller: routing.Caller{Kind: routing.CallerStepWriter, Record: "a step record"}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Write one run of one step of the issue's workflow, a bearer naming its session in actor: the Legion daemon writes it at the run's start and at its " +
			"end under one id, the uuid it derives for the run. Each field the record does not hold yet is set and " +
			"every field it holds is left, but returned_to, which only the write that sets the result sets, so a start and an end land in " +
			"either order; a field left out or null states nothing, and so does an empty text, while returned_to 0 " +
			"names place 0, the retro's. The first write of a run names its task, step, kind, role and generation. " +
			"The daemon can project a positive start_ordinal so reports can identify the current run before it binds. " +
			"repo and pull_request name the pull request the run worked on, its repository as owner/name and its " +
			"number from 1, stated together or not at all. end_commit is the head an acceptance a " +
			"person records accepts, which it names here; the daemon's write takes none, and the commits write " +
			"sets a run's commits. " +
			"The actor must be session legion-daemon:<PROJECT> of the issue's project, or session legion-daemon:<P> of " +
			"another project's daemon whose broker token holds legion-status, names P and proves that session (403 STEP_WRITER otherwise). " +
			"Before the airlock a bearer caller names its own session, so a caller whose credential proves no session " +
			"and acts for no person, such as the shared token, can name the session of the issue's project's daemon. " +
			stepAssigneeText + "A broker token that proves the session of the issue's " +
			"project's daemon writes only while it holds legion-status. " + stepEventText + " Answers 200 the " +
			"record as it stands after the write, " + stepRecordText + "; a body every field of which the record " +
			"holds as sent answers the record and writes nothing. A value outside its form is 400 STEP_INPUT naming " +
			"the field, an id whose record is a run of another issue 409 STEP_OTHER_ISSUE, and a write that names no " +
			"identity to an id no record has 404 STEP_NOT_FOUND; 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  (&Server{Server: s}).putIssueStepV2,
		Resource: "steps", Kind: routing.KindItem, Key: "{id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: stepWriteInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.StepRecord{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		IDs:         &routing.IDRoute{Reason: "a step record id: the uuid the Legion daemon derives for one run of one step"},
		Refusals:    stepWriteRefusals(),
		RefusalForm: routing.RefusalProblem,
		Going: goingapi.Declared{Own: goingapi.OwnApproval, Row: "Record your acceptance of", Picks: goingAcceptancePicks, New: "id", Fills: []string{"result"}, Now: map[string]string{"ended_at": "result"},
			Together: [][]string{{"repo", "pull_request"}}, Words: goingAcceptanceWords, Leaves: goingapi.LeavesMade, Example: "record that I accept pull request 70 of acme/widgets on this issue: passed",
			Pull:     goingapi.PullHead{Commit: "end_commit", Repo: "repo", Number: "pull_request", Read: "GET /issues/{key}/pull-requests", When: map[string]any{"result": "passed"}},
			Unfilled: goingAcceptanceUnfilled("actor", "type", "agent", "session", "model", "set_model", "profile", "answers", "returned_to", "report", "start_ordinal")},
	}
})
