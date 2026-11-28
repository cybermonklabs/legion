package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/issues/{key}/steps/{id}/commits",
	Auth:        authAny,
	Description: "Write the commits of one run of one step {actor, start_commit?, end_commit?, fix_check?, task?, step?, kind?, role?, type?, agent?, generation?}: start_commit and end_commit are the commits the run's task's head was at when the run started and when it ended, each 40 lowercase hexadecimal digits, and fix_check is the block id of the CI check a fix run fixes, which only a run of kind step names. The Legion daemon writes them under the id of the run, with the fields of its identity PUT /api/v1/issues/{key}/steps/{id} takes, which make the record where the run's start and end have not landed yet; each field the record does not hold yet is set and every field it holds is left, so each is written once and lands before or after the run's start and end, and a field left out, null or empty states nothing. The actor must be session legion-daemon:<PROJECT> of the issue's project, or session legion-daemon:<P> of another project's daemon whose broker token names P and proves that session (403 STEP_WRITER otherwise). A bearer caller names its own session, so any caller whose credential proves no session can name the session of the issue's project's daemon. A closed issue takes it, and no write appends an issue event. Answers 200 with the record as it stands after the write and its attempt. A commit outside its form and a fix_check of a record of kind retro or merge, by the kind the body names or the kind the record holds, are 400 STEP_INPUT naming the field, and a fix_check holding U+0000 is 400 NUL_CHARACTER; an id whose record is a run of another issue is 409 STEP_OTHER_ISSUE, and an issue Dispatch does not know 404 ISSUE_NOT_FOUND.",
	Handler:     (*server).putIssueStepCommits,
	WriteClass:  scopeProject,
	ID:          &idRoute{Reason: "a step record id: the uuid the Legion daemon derives for one run of one step"},
	Shape: routeShape{
		Status: http.StatusOK, Response: model.StepRecord{}, Request: stepCommitsInput{},
	},
})
