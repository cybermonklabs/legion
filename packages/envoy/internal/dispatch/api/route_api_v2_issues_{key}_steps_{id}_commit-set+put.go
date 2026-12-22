package api

import (
	"net/http"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/commit-set", Auth: authAny,
		Description: "Write the commits of one run of one step {actor, start_commit?, end_commit?, fix_check?, fix_checks?, task?, " +
			"step?, kind?, role?, type?, agent?, generation?}, one declaration that /api/v1 and /api/v2 serve and " +
			"answer alike: start_commit and end_commit are the commits the run's task's head was at when the run " +
			"started and when it ended, each " + commitid.Words + ". fix_check is the first check that the repair takes; " +
			"fix_checks lists all its checks at the end where it took more than one. Only a step can name these checks. The Legion daemon writes them under the id " +
			"of the run, with the fields of its identity PUT /issues/{key}/steps/{id} takes, which make the record " +
			"where the run's start and end have not landed yet; each field the record does not hold yet is set and " +
			"every field it holds is left, so each is written once and lands before or after the run's start and " +
			"end, and a field left out, null or empty states nothing. The actor must be session " +
			"legion-daemon:<PROJECT> of the issue's project, or session legion-daemon:<P> of another project's " +
			"daemon whose broker token holds legion-status, names P and proves that session (403 STEP_WRITER " +
			"otherwise). Before the airlock a bearer caller names its own session, so a caller whose credential " +
			"proves no session and acts for no person, such as the shared token, can name the session of the " +
			"issue's project's daemon. " + stepAssigneeText + "A broker token that " +
			"proves the session of the issue's project's daemon writes only while it holds legion-status. A closed " +
			"issue takes it too, and no write appends an issue event. Answers 200 the record as it stands after the " +
			"write, " + stepRecordText + "; a body every field of which the record holds as sent answers the record " +
			"and writes nothing. A commit outside its form, duplicate or empty fix_checks entries, or checks named " +
			"by a retro or merge are 400 STEP_INPUT; a check id holding U+0000 is 400 NUL_CHARACTER. An id whose record is a run of another issue is 409 " +
			"STEP_OTHER_ISSUE, a write that names no identity to an id no record has 404 STEP_NOT_FOUND, and an " +
			"issue that does not exist 404 ISSUE_NOT_FOUND.",
		Handler:  s.putIssueStepCommits,
		Resource: "commit-set", Kind: kindSingleton,
		Body:  requestBody{Kind: bodyJSON, Type: stepCommitsInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: model.StepRecord{}},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		IDs:      &idRoute{Reason: "a step record id: the uuid the Legion daemon derives for one run of one step"},
		Refusals: stepWriteRefusals(),
	}
})
