package earlierwork

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func stepWrite(caller routing.CallerKind, resource string, kind routing.ResourceKind, key, id string) routing.Policy {
	return routing.Policy{
		Caller: routing.Caller{Kind: caller, Record: "a step record"}, Scope: routing.ScopeProject,
		Sight: routing.SightPath, FullMembersOnly: true,
		Resource: resource, Kind: kind, Key: key,
		IDs: &routing.IDRoute{Reason: "a step record id: the uuid the Legion daemon derives for " + id},
		Refusals: []apicode.Refusal{
			unreadable, ownerBusy, issueMissing, wrongWriter,
			{Condition: apicode.StepMissing, Code: apicode.StepNotFound},
			{Condition: apicode.StepInputInvalid, Code: apicode.StepInput},
			{Condition: apicode.StepOfAnotherIssue, Code: apicode.StepOtherIssue},
		},
	}
}

var WriteStep = routing.Declare(Operations, routing.Operation[StepInput, StepAnswer]{
	Huma: operation(http.MethodPut, "/issues/{key}/steps/{id}", "Write one run of one step of the issue's workflow, a bearer naming its session in actor: the Legion daemon "+
		"writes it at the run's start and at its end under one id, the uuid it derives for the run. Each field the "+
		"record does not hold yet is set and every field it holds is left, but returned_to, which only the write that "+
		"sets the result sets, so a start and an end land in either order; a field left out or null states nothing, and "+
		"so does an empty text, while returned_to 0 names place 0, the retro's. The first write of a run names its task, "+
		"step, kind, role and generation. The daemon can project a positive start_ordinal so reports can identify the "+
		"current run before it binds. repo and pull_request name the pull request the run worked on, its repository as "+
		"owner/name and its number from 1, stated together or not at all. end_commit is the head an acceptance a person "+
		"records accepts, which it names here; the daemon's write takes none, and the commits write sets a run's "+
		"commits. The actor must be session legion-daemon:<PROJECT> of the issue's project, or session legion-daemon:<P> "+
		"of another project's daemon whose broker token holds legion-status, names P and proves that session (403 "+
		"STEP_WRITER otherwise, or 403 ACTOR_SESSION_MISMATCH where the token proves another session). Before the "+
		"airlock a bearer caller names its own session, so a caller whose credential proves no session and acts for no "+
		"person, such as the shared token, can name the session of the issue's project's daemon. "+
		StepAssigneeText+
		"A broker token that proves the session of the issue's project's daemon writes only while it holds "+
		"legion-status. "+
		StepEventText+
		" Answers 200 the record as it stands after the write, "+
		StepRecordText+
		"; a body every field of which the record holds as sent answers the record and writes nothing. A value outside "+
		"its form is 400 STEP_INPUT naming the field, an id whose record is a run of another issue 409 STEP_OTHER_ISSUE, "+
		"and a write that names no identity to an id no record has 404 STEP_NOT_FOUND; 404 ISSUE_NOT_FOUND for an issue "+
		"that does not exist."),
	Policy: stepWrite(routing.CallerStepWriter, "steps", routing.KindItem, "{id}", "one run of one step"),
})

var WriteStepCommits = routing.Declare(Operations, routing.Operation[StepCommits, StepAnswer]{
	Huma:   operation(http.MethodPut, "/issues/{key}/steps/{id}/commit-set", StepCommitsText(apicode.InvalidInput.Name())),
	Policy: stepWrite(routing.CallerStepWriter, "commit-set", routing.KindSingleton, "", "one run of one step"),
})

var WriteStepExperiment = routing.Declare(Operations, routing.Operation[StepExperiment, StepAnswer]{
	Huma: operation(http.MethodPut, "/issues/{key}/steps/{id}/experiment", "Write the experiment and the variant of a run's issue, a bearer naming its session in actor: experiment is the "+
		"experiment a draw put the issue in and variant the variant it drew there, each a name of 1 to 32 characters of "+
		"a-z, 0-9 and -. The Legion daemon writes it under the id of the run, after the run's own write, with the fields "+
		"PUT /api/v2/issues/{key}/steps/{id} takes, which make the record where the run's start and end have not landed "+
		"yet; each field the record does not hold yet is set and every field it holds is left, but returned_to, which "+
		"only the write that sets the result sets, so the experiment and the variant are written once. The actor must be "+
		"session legion-daemon:<PROJECT> of the issue's project, or session legion-daemon:<P> of another project's "+
		"daemon whose broker token holds legion-status, names P and proves that session (403 STEP_WRITER otherwise, or "+
		"403 ACTOR_SESSION_MISMATCH where the token proves another session). Before the airlock a bearer caller names "+
		"its own session, so a caller whose credential proves no session and acts for no person, such as the shared "+
		"token, can name the session of the issue's project's daemon; a credential that acts for a person, a sign-in, a "+
		"personal agent token or a broker token that holds person, is refused whatever session it names, with 403 "+
		"ACTOR_SESSION_MISMATCH where an agent token without the scope person names a Legion daemon's session or another "+
		"person's, and with 403 STEP_WRITER otherwise. A broker token that proves the session of the issue's project's "+
		"daemon writes only while it holds legion-status. "+
		StepEventText+
		" Answers 200 the record as it stands after the write, "+
		StepRecordText+
		"; a body every field of which the record holds as sent answers the record and writes nothing. A body naming "+
		"neither, one naming one alone, and a name outside its form are 400 STEP_INPUT naming the field, an id whose "+
		"record is a run of another issue 409 STEP_OTHER_ISSUE, and a write that names no identity to an id no record "+
		"has 404 STEP_NOT_FOUND; 404 ISSUE_NOT_FOUND for an issue that does not exist, once its rule admits the writer."),
	Policy: stepWrite(routing.CallerLegionDaemon, "experiment", routing.KindSingleton, "", "one run of one step"),
})

var WriteStepRating = routing.Declare(Operations, routing.Operation[StepRating, StepAnswer]{
	Huma: operation(http.MethodPut, "/issues/{key}/steps/{id}/rating", fmt.Sprintf("Write the rating of a retro's run, a bearer naming its session in actor: rating, %d to %d, is how well "+
		"the plan the issue ran fit its work in the view of the agent that did the retro, and rating_reason its "+
		"reason, not blank and at most %d characters counted as Unicode code points. The Legion daemon writes it under the id of the "+
		"retro's run, with the fields PUT /api/v2/issues/{key}/steps/{id} takes, which make the record where "+
		"the retro's start and end have not landed yet; each field the record does not hold yet is set and "+
		"every field it holds is left, but returned_to, which only the write that sets the result sets, so the "+
		"rating is written once and lands before or after the retro's end. The actor must be session "+
		"legion-daemon:<PROJECT> of the issue's project, or session legion-daemon:<P> of another project's daemon "+
		"whose broker token holds legion-status, names P and proves that session (403 STEP_WRITER otherwise, or "+
		"403 ACTOR_SESSION_MISMATCH where the token proves another session). Before the airlock a "+
		"bearer caller names its own session, so a caller whose credential proves no session and acts for no "+
		"person, such as the shared token, can name the session of the issue's project's daemon; a credential that "+
		"acts for a person, a sign-in, a personal agent token or a broker token that holds person, is refused "+
		"whatever session it names, with 403 ACTOR_SESSION_MISMATCH where an agent token without the scope person "+
		"names a Legion daemon's session or another person's, and with 403 STEP_WRITER otherwise. A broker token "+
		"that proves the session of the issue's project's "+
		"daemon writes only while it holds legion-status. "+StepEventText+" Answers 200 the record as it stands "+
		"after the write, "+StepRecordText+"; a body every field of which the record holds as sent answers the "+
		"record and writes nothing. A rating or reason outside its form, and a record that is not a retro's, "+
		"are 400 STEP_INPUT naming the field, an id whose record is a run of another issue 409 "+
		"STEP_OTHER_ISSUE, and a write that names no identity to an id no record has 404 STEP_NOT_FOUND; 404 "+
		"ISSUE_NOT_FOUND for an issue that does not exist, once its rule admits the writer.",
		contracts.PlanRatingLeast, contracts.PlanRatingMost, contracts.PlanReasonMax)),
	Policy: stepWrite(routing.CallerLegionDaemon, "rating", routing.KindSingleton, "", "the run of a retro"),
})

type StepInput struct {
	routing.Chain
	Issue string `path:"key"`
	ID    string `path:"id"`
	Body  StepWriteInput
}

type StepCommits struct {
	routing.Chain
	Issue string `path:"key"`
	ID    string `path:"id"`
	Body  StepCommitsInput
}

type StepExperiment struct {
	routing.Chain
	Issue string `path:"key"`
	ID    string `path:"id"`
	Body  StepExperimentInput
}

type StepRating struct {
	routing.Chain
	Issue string `path:"key"`
	ID    string `path:"id"`
	Body  StepRatingInput
}

type StepAnswer struct{ Body model.StepRecord }

type StepWriteInput struct {
	Actor *model.Actor `json:"actor"`
	report.StepWrite
}

type StepRatingInput struct {
	Actor *model.Actor `json:"actor"`
	report.StepRatingWrite
}

type StepExperimentInput struct {
	Actor *model.Actor `json:"actor"`
	report.StepExperimentWrite
}

type StepCommitsInput struct {
	Actor *model.Actor `json:"actor"`
	report.StepCommitsWrite
}

// StepCommitsText describes the write of a run's commits, of which nul is the code of a fix_check that
// holds U+0000: /api/v1 and /api/v2 answer that one alone apart.
func StepCommitsText(nul string) string {
	return "Write the commits of one run of one step {actor, start_commit?, end_commit?, fix_check?, task?, step?, kind?, " +
		"role?, type?, agent?, generation?}: start_commit and end_commit are the commits the run's task's head was at " +
		"when the run started and when it ended, each " +
		commitid.Words +
		", and fix_check is the block id of the CI check a fix run fixes, which only a run of kind step names. The " +
		"Legion daemon writes them under the id of the run, with the fields of its identity PUT /issues/{key}/steps/{id} " +
		"takes, which make the record where the run's start and end have not landed yet; each field the record does not " +
		"hold yet is set and every field it holds is left, so each is written once and lands before or after the run's " +
		"start and end, and a field left out, null or empty states nothing. The actor must be session " +
		"legion-daemon:<PROJECT> of the issue's project, or session legion-daemon:<P> of another project's daemon whose " +
		"broker token holds legion-status, names P and proves that session (403 STEP_WRITER otherwise, or 403 " +
		"ACTOR_SESSION_MISMATCH where the token proves another session). Before the airlock a bearer caller names its " +
		"own session, so a caller whose credential proves no session and acts for no person, such as the shared token, " +
		"can name the session of the issue's project's daemon. " +
		StepAssigneeText +
		"A broker token that proves the session of the issue's project's daemon writes only while it holds " +
		"legion-status. " +
		StepEventText +
		" Answers 200 the record as it stands after the write, " +
		StepRecordText +
		"; a body every field of which the record holds as sent answers the record and writes nothing. A commit outside " +
		"its form and a fix_check of a record of kind retro or merge, by the kind the body names or the kind the record " +
		"holds, are 400 STEP_INPUT naming the field, and a fix_check holding U+0000 is 400 " +
		nul +
		"; an id whose record is a run of another issue is 409 STEP_OTHER_ISSUE, a write that names no identity to an id " +
		"no record has 404 STEP_NOT_FOUND, and an issue that does not exist 404 ISSUE_NOT_FOUND."
}

// StepRecordText says what a run's record holds beside what its writes name.
const StepRecordText = "attempt its place from 1 among the issue's runs of the same task, step and kind that the caller sees, " + StepMembersText

// StepMembersText is StepRecordText without the run's place among the runs of its step.
const StepMembersText = "rating and " +
	"rating_reason a retro's alone, experiment and variant the experiment a draw put the issue in and the " +
	"variant it drew there, start_commit, end_commit and fix_check the commits the run's task's head was at " +
	"when it started and when it ended and the block id of the CI check a fix run fixes, and repo and " +
	"pull_request the pull request the run worked on, its repository as owner/name and its number, each null " +
	"where the run holds none"

const StepEventText = "A closed issue takes a write too, and a write that sets a field appends one step.recorded, " +
	"carrying the record as this route answers it, but for attempt, which each read of the event counts for its own " +
	"reader, and changed, the fields that write set; a write that sets no field appends none. The event is published on notifications.dispatch.record.<PROJECT>.<KEY>.step.recorded, " +
	"with issue_key and project in the event: no issue owns it, so no issue event list holds it and the write never " +
	"moves the issue's sequence. It is quiet and notifies nobody."

const StepAssigneeText = "A credential that acts for a person, a sign-in, a personal agent token or a broker token " +
	"that holds person, writes only a run of role acceptance and kind step, and only as the issue's assignee, on " +
	"any issue, Legion's included: the run records that person as its maker, with the session the credential " +
	"acted through, and the person writes only a run it made. Its id is a random (version 4) uuid, or its " +
	"acceptance id: the version 5 uuid, in the namespace defc261e-1c99-5eb3-8b55-0df00d117e45, of the name " +
	"<issue>/<repo>/<pull_request>/<end_commit> of the record's own values, so the write that makes it names its " +
	"repo, pull_request and end_commit; any other id is 400 STEP_INPUT. It states only its task, step, kind, " +
	"role, generation, started_at, ended_at, result, repo, pull_request, start_commit and end_commit. The " +
	"issue's claim confers nothing. The merge bot's gate can count such a run only on a non-Legion pull " +
	"request. A pull request is Legion if it uses its issue's Legion branch or a record from a proven " +
	"Legion daemon session for the issue names it. Another person, an issue with no assignee, a run " +
	"another writer made, a run of another role or kind, any other field and any other route of the " +
	"run are 403 STEP_WRITER, even where the body changes nothing the run holds. "
