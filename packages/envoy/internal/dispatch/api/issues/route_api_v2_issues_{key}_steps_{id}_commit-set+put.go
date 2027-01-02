package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/commit-set", Caller: routing.Caller{Kind: routing.CallerStepWriter, Record: "a step record"},
		Sight: routing.SightPath,
		Description: "Write the commits of one run of one step {actor, start_commit?, end_commit?, fix_check?, task?, " +
			"step?, kind?, role?, type?, agent?, generation?}, one declaration that /api/v1 and /api/v2 serve and " +
			"answer alike: start_commit and end_commit are the commits the run's task's head was at when the run " +
			"started and when it ended, each " + commitid.Words + ", and fix_check is the block id of the CI " +
			"check a fix run fixes, which only a run of kind step names. The Legion daemon writes them under the id " +
			"of the run, with the fields of its identity PUT /issues/{key}/steps/{id} takes, which make the record " +
			"where the run's start and end have not landed yet; each field the record does not hold yet is set and " +
			"every field it holds is left, so each is written once and lands before or after the run's start and " +
			"end, and a field left out, null or empty states nothing. The actor must be session " +
			"legion-daemon:<PROJECT> of the issue's project, or session legion-daemon:<P> of another project's " +
			"daemon whose broker token holds legion-status, names P and proves that session (403 STEP_WRITER " +
			"otherwise). Before the airlock a bearer caller names its own session, so a caller whose credential " +
			"proves no session and acts for no person, such as the shared token, can name the session of the " +
			"issue's project's daemon. " + stepAssigneeText + "A broker token that " +
			"proves the session of the issue's project's daemon writes only while it holds legion-status. " +
			stepEventText + " Answers 200 the record as it stands after the " +
			"write, " + stepRecordText + "; a body every field of which the record holds as sent answers the record " +
			"and writes nothing. A commit outside its form and a fix_check of a record of kind retro or merge, by " +
			"the kind the body names or the kind the record holds, are 400 STEP_INPUT naming the field, and a " +
			"fix_check holding U+0000 is 400 NUL_CHARACTER; an id whose record is a run of another issue is 409 " +
			"STEP_OTHER_ISSUE, a write that names no identity to an id no record has 404 STEP_NOT_FOUND, and an " +
			"issue that does not exist 404 ISSUE_NOT_FOUND.",
		Handler:  (&Server{Server: s}).putIssueStepCommits,
		Resource: "commit-set", Kind: routing.KindSingleton,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: stepCommitsInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.StepRecord{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		IDs:         &routing.IDRoute{Reason: "a step record id: the uuid the Legion daemon derives for one run of one step"},
		Refusals:    stepWriteRefusals(),
		RefusalForm: routing.RefusalProblem,
		Going: goingapi.Declared{Own: goingapi.OwnApproval, Row: "Record the commits of your acceptance", Picks: goingAcceptancePicks, Words: goingAcceptanceWords, Once: true,
			Example: "my acceptance of this issue accepts commit 9f2e1c0a9f2e1c0a9f2e1c0a9f2e1c0a9f2e1c0a", Unfilled: goingAcceptanceUnfilled("actor", "fix_check", "type", "agent")},
	}
})
