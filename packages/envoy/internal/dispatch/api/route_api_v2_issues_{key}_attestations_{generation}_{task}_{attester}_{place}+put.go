package api

import (
	"net/http"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/attestations/{generation}/{task}/{attester}/{place}", Auth: authAny,
		Description: "Write one attestation of the issue {actor, step, entry, attempt, source_head, read_head, verdict, " +
			"report?, task_block_id?, attester_block_id?, repo?, pull_request?}, served alike at /api/v1 and /api/v2: " +
			"the verdict recorded in generation {generation} (from 1) on task {task} by the step at {place} (from 1) of task {attester}. " +
			"step identifies the reporting run when known, entry is the standing entry used to order verdicts, " +
			"and attempt is the join attempt (entry and attempt are 0 or more), " +
			"source_head the head of {task} the step read and read_head the head it read it at (each " + commitid.Words +
			"), verdict pass, fail or read (a reviewer's completed read, no approval), and report the " +
			"handoff the attesting completion named (a UUID, left out, null or empty for none). " +
			"The optional block IDs of {task} and {attester} distinguish tasks that reuse the same slug. " +
			"Use both repo and pull_request, or omit both. The store saves the owner/name repository in lowercase. " +
			"The pull request number must be positive. The block IDs and pull request, when supplied, are part of the attestation key. " +
			"With a pull request, read_head is the head of that pull request the step read, while source_head stays the head of " +
			"{task} in its own repository, which a linked pull request's need not share: a reader compares a pull request's head " +
			"with read_head, never with source_head. " +
			"For a named pull request, the newest written_at, on the database's clock, wins, then the highest attempt, then the highest entry. " +
			"Without a pull request, the highest attempt wins, then the highest entry. " +
			"A write that loses or repeats the held fact changes nothing. The actor must be session " +
			"legion-daemon:<PROJECT> of the issue's project, or session legion-daemon:<P> of another project's daemon " +
			"whose broker token holds legion-status, names P and proves that session (403 STEP_WRITER otherwise); a " +
			"credential that acts for a person is 403 STEP_WRITER whatever session it names. A closed issue takes it " +
			"too, and no write appends an issue event. Answers 200 the attestation as it stands after the write: " +
			"{issue, generation, task, attester, place, task_block_id?, attester_block_id?, repo, pull_request, step, entry, attempt, " +
			"source_head, read_head, verdict, report, writer, written_at}. " +
			"repo and pull_request are null when the attestation names no pull request. report is null when no handoff was named. " +
			"writer and written_at identify the write that last set the fact. " +
			"A missing required member or a value outside its form is 400 STEP_INPUT naming it. " +
			"An unknown issue is 404 ISSUE_NOT_FOUND.",
		Handler:  s.putIssueAttestation,
		Resource: "attestations", Kind: kindItem, Key: "{generation}/{task}/{attester}/{place}",
		Body:  requestBody{Kind: bodyJSON, Type: attestationInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: model.AttestationRecord{}},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		Refusals: attestationWriteRefusals(),
	}
})
