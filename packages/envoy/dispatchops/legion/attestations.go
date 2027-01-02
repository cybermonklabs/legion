package legion

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Attest records the verdict of one step of a plan on a task. Its handler checks the values of the body,
// since Huma would answer each wrong one INVALID_INPUT in the place of STEP_INPUT, which the daemon reads.
var Attest = routing.Declare(Operations, routing.Operation[AttestInput, AttestAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPut,
		Path:   "/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
		Description: "Write one attestation of the issue {actor, step, entry, attempt, source_head, read_head, verdict, " +
			"report?, task_block_id?, attester_block_id?}, served alike at /api/v1 and /api/v2: the verdict the step at {place} " +
			"(from 1) of task {attester} gave in the plan's generation {generation} (from 1) on the work of task {task}. " +
			"step is the attesting run's step record id, entry and attempt that run's entry and join attempt (0 or more), " +
			"source_head the head of {task} the step read and read_head the head it read it at (each " + commitid.Words +
			"), verdict pass, fail or read (a reviewer's completed read, no approval), and report the " +
			"handoff the attesting completion named (a uuid; left out, null or empty for none). The Legion daemon writes " +
			"each under its key, including the optional block IDs. This route names no pull request: repo and pull_request " +
			"are null. To name one, use the pull-request-attestations route. A write at an earlier attempt and entry " +
			"keeps the current fact but still records the run. A fail or read revokes other sources' evidence at " +
			"equal or earlier attempts and entries for the same key. The actor must be session " +
			"legion-daemon:<PROJECT> of the issue's project, or session legion-daemon:<P> of another project's daemon " +
			"whose broker token holds legion-status, names P and proves that session (403 STEP_WRITER otherwise, or " +
			"403 ACTOR_SESSION_MISMATCH where the token proves another session); a " +
			"credential that acts for a person is refused whatever session it names, with 403 ACTOR_SESSION_MISMATCH " +
			"where an agent token without the scope person names a Legion daemon's session or another person's, and with " +
			"403 STEP_WRITER otherwise. A closed issue takes it " +
			"too, and no write appends an issue event. Answers 200 the attestation as it stands after the write: " +
			"{issue, generation, task, attester, place, task_block_id?, attester_block_id?, repo, pull_request, " +
			"step, entry, attempt, source_head, read_head, verdict, report, writer, written_at}. " +
			"A missing required member or a value outside its form is 400 STEP_INPUT naming it, " +
			"and an issue that does not exist 404 ISSUE_NOT_FOUND, once its rule admits the writer.",
		SkipValidateBody: true,
	},
	Policy: attestPolicy("attestations", "{generation}/{task}/{attester}/{place}"),
})

// AttestPullRequest records the same verdict under the pull request of the task.
var AttestPullRequest = routing.Declare(Operations, routing.Operation[AttestPullRequestInput, AttestAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPut,
		Path:   "/issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}",
		Description: "Write the attestation of {task} by step {place} of {attester} in {generation}, under the " +
			"attested task's own pull request {owner}/{repo} #{number}. Dispatch stores the repository in lowercase. " +
			"read_head is the head of that pull request the step attested. Dispatch does not require a stored pull " +
			"request. To write an attestation naming none, use PUT /issues/{key}/attestations/{generation}/{task}/" +
			"{attester}/{place}. The body and daemon authorization are the same on both routes. " +
			"Answers 200 with the record as it stands after the write. A pass counts only for its own pull request; " +
			"a fail or read at an equal or newer attempt and entry revokes other sources' evidence for the same task " +
			"and step. Correcting that run withdraws its revocation. An invalid pair is 400 STEP_INPUT.",
		SkipValidateBody: true,
	},
	Policy: attestPolicy("pull-request-attestations", "{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}"),
})

func attestPolicy(resource, key string) routing.Policy {
	return routing.Policy{
		Versions:        routing.OnlyInternal,
		Internal:        routing.InternalAddress{Programs: []routing.Program{routing.LegionDaemon}},
		Caller:          routing.Caller{Kind: routing.CallerLegionDaemon, Record: "an attestation record"},
		Sight:           routing.SightPath,
		FullMembersOnly: true,
		Resource:        resource,
		Kind:            routing.KindItem,
		Key:             key,
		Scope:           routing.ScopeProject,
		ProjectOf:       routing.ProjectPathIssue,
		SharedKeysOf:    "PUT /api/v2/issues/{key}/" + resource + "/" + key,
		Refusals: []apicode.Refusal{
			{Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull},
			{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
			{Condition: apicode.StepInputInvalid, Code: apicode.StepInput},
			{Condition: apicode.StepWriterNotTheDaemon, Code: apicode.StepWriter},
		},
	}
}

// AttestedStep is the place of an attestation in its issue's plan, as the path states it. The handler
// reads its numbers, and answers a malformed one STEP_INPUT.
type AttestedStep struct {
	Issue      string `path:"key"`
	Generation string `path:"generation"`
	Task       string `path:"task"`
	Attester   string `path:"attester"`
	Place      string `path:"place"`
}

type AttestInput struct {
	routing.Chain
	AttestedStep
	Body AttestationInput
}

type AttestPullRequestInput struct {
	routing.Chain
	AttestedStep
	Owner  string `path:"owner"`
	Repo   string `path:"repo"`
	Number string `path:"number"`
	Body   AttestationInput
}

// AttestationInput is what the attesting step read and decided, with the daemon that writes it.
type AttestationInput struct {
	Actor *model.Actor `json:"actor"`
	report.AttestationWrite
}

// AttestAnswer is the attestation as it stands after the write.
type AttestAnswer struct{ Body model.AttestationRecord }
