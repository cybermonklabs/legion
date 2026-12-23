package api

import (
	"net/http"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/attestations/{generation}/{task}/{attester}/{place}", Auth: authAny,
		Sight: sightPath,
		Description: "Write one attestation of the issue {actor, step, entry, attempt, source_head, read_head, verdict, " +
			"report?, task_block_id?, attester_block_id?}, served alike at /api/v1 and /api/v2: the verdict the step at {place} " +
			"(from 1) of task {attester} gave in the plan's generation {generation} (from 1) on the work of task {task}. " +
			"step is the attesting run's step record id, entry and attempt that run's entry and join attempt (0 or more), " +
			"source_head the head of {task} the step read and read_head the head it read it at (each " + commitid.Words +
			"), verdict pass, fail or read (a reviewer's completed read, no approval), and report the " +
			"handoff the attesting completion named (a uuid; left out, null or empty for none). The Legion daemon writes " +
			"each attestation under its key, including the optional block IDs of {task} and {attester}. Within that key, " +
			"a write with the same or a higher attempt and entry, compared in that order, replaces the fact whole. " +
			"A lower pair or a repeat of the held fact changes nothing. An authorized Legion daemon " +
			"must use a broker token with legion-status that proves its session. A daemon from another project must " +
			"use a token that also names its own project. Dispatch refuses unauthorized writers and credentials " +
			"without the required session proof with 403 STEP_WRITER, even on replay and regardless of proven_sessions. " +
			"A closed issue takes the write, and it appends no issue event. Answers 200 the attestation as it stands after the write: " +
			"{issue, generation, task, attester, place, task_block_id?, attester_block_id?, step, entry, attempt, " +
			"source_head, read_head, verdict, report, writer, written_at}, report null for none and writer and " +
			"written_at those of the write that last set it. " +
			"A missing required member or a value outside its form is 400 STEP_INPUT naming it, " +
			"and an issue that does not exist 404 ISSUE_NOT_FOUND.",
		Handler:  s.putIssueAttestation,
		Resource: "attestations", Kind: kindItem, Key: "{generation}/{task}/{attester}/{place}",
		Body:  requestBody{Kind: bodyJSON, Type: attestationInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: model.AttestationRecord{}},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		Refusals: attestationWriteRefusals(),
	}
})
