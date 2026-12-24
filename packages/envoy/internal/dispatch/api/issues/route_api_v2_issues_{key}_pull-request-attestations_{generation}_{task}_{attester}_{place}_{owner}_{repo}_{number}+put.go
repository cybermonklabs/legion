package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apiroute"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func PullRequestAttestationsWriteRoute(handler http.HandlerFunc) apiroute.Row {
	return apiroute.Row{
		Method: http.MethodPut, Pattern: "/issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}", Auth: apiroute.AuthAny,
		Sight: apiroute.SightPath,
		Description: "Write the attestation of {task} by step {place} of {attester} in {generation}, under the " +
			"attested task's own pull request {owner}/{repo} #{number}. Dispatch stores the repository in lowercase. " +
			"read_head is the head of that pull request the step attested. Dispatch does not require a stored pull " +
			"request. To write an attestation naming none, use PUT /issues/{key}/attestations/{generation}/{task}/" +
			"{attester}/{place}. The body and daemon authorization are the same on both routes. " +
			"Answers 200 with the record as it stands after the write. A pass counts only for its own pull request; " +
			"a fail or read at an equal or newer attempt and entry revokes other sources' evidence for the same task " +
			"and step. Correcting that run withdraws its revocation. An invalid pair is 400 STEP_INPUT.",
		Handler:  handler,
		Resource: "pull-request-attestations", Kind: apiroute.KindItem, Key: "{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}",
		Body:  apiroute.RequestBody{Kind: apiroute.BodyJSON, Type: AttestationInput{}},
		Shape: apiroute.Shape{Status: http.StatusOK, Response: model.AttestationRecord{}},
		Scope: apiroute.ScopeProject, ProjectOf: apiroute.ProjectPathIssue,
	}
}
