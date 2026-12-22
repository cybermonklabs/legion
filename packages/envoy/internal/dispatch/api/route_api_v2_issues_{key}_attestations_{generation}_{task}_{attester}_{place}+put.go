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
			"report?}, one declaration that /api/v1 and /api/v2 serve and answer alike: the verdict the step at {place} " +
			"(from 1) of task {attester} gave in the plan's generation {generation} (from 1) on the work of task {task}. " +
			"step is the attesting run's step record id, entry and attempt that run's entry and join attempt (0 or more), " +
			"source_head the head of {task} the step read and read_head the head it read it at (each " + commitid.Words +
			"), verdict pass, fail or read (a reviewer's completed read, no approval), and report the " +
			"handoff the attesting completion named (a uuid; left out, null or empty for none). The Legion daemon writes " +
			"each attestation under its key; a write whose attempt and entry are not below the ones the attestation " +
			"holds replaces step, entry, attempt, source_head, read_head, verdict and report whole, a write below them " +
			"changes nothing, and a write of the fact the attestation holds writes nothing. The actor must be session " +
			"legion-daemon:<PROJECT> of the issue's project, or session legion-daemon:<P> of another project's daemon " +
			"whose broker token holds legion-status, names P and proves that session (403 STEP_WRITER otherwise); a " +
			"credential that acts for a person is 403 STEP_WRITER whatever session it names. A closed issue takes it " +
			"too. A write that sets the attestation's fact appends one attestation.recorded, its payload {issue, " +
			"generation, task, attester, place, step, entry, attempt, source_head, read_head, verdict, report} as the " +
			"attestation holds them after the write; a write that changes nothing appends none. The event is " +
			"published on notifications.dispatch.record.<PROJECT>.<KEY>.attestation.recorded, with issue_key and " +
			"project in the event: no issue owns it, so no issue event list holds it and the write never moves the " +
			"issue's sequence. It is quiet and notifies nobody. " +
			"Answers 200 the attestation as it stands after the write: " +
			"{issue, generation, task, attester, place, step, entry, attempt, source_head, read_head, verdict, report, " +
			"writer, written_at}, report null for none and writer and written_at those of the write that last set it. " +
			"A member left out but report, a place of the path or a value outside its form is 400 STEP_INPUT naming it, " +
			"and an issue that does not exist 404 ISSUE_NOT_FOUND.",
		Handler:  s.putIssueAttestation,
		Resource: "attestations", Kind: kindItem, Key: "{generation}/{task}/{attester}/{place}",
		Body:  requestBody{Kind: bodyJSON, Type: attestationInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: model.AttestationRecord{}},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		Refusals: attestationWriteRefusals(),
	}
})
