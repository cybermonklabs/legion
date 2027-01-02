package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}", Caller: routing.Caller{Kind: routing.CallerLegionDaemon, Record: "an attestation record", ProvenIssueDaemon: true}, Versions: routing.OnlyV2,
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionDaemon}},
		Sight:    routing.SightPath, FullMembersOnly: true,
		Description: "Write the attestation of {task} by step {place} of {attester} in {generation}, under the " +
			"attested task's own pull request {owner}/{repo} #{number}. Dispatch stores the repository in lowercase. " +
			"read_head is the head of that pull request the step attested. Dispatch does not require a stored pull " +
			"request. To write an attestation naming none, use PUT /issues/{key}/attestations/{generation}/{task}/" +
			"{attester}/{place}. Both routes take the same body. " + attestationWriteAuthority +
			"Answers 200 with the record as it stands after the write. A pass counts only for its own pull request; " +
			"a fail or read at an equal or newer attempt and entry revokes other sources' evidence for the same task " +
			"and step. Correcting that run withdraws its revocation. An invalid pair is 400 STEP_INPUT.",
		Handler:                (&Server{Server: s}).putIssuePullRequestAttestation,
		AuthorizeStoredSuccess: (&Server{Server: s}).authorizeStoredAttestation,
		Resource:               "pull-request-attestations", Kind: routing.KindItem, Key: "{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: attestationInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.AttestationRecord{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue, OwnProjectOnly: true,
		GoingExempt: goingWriteLegionRecord,
		Refusals:    attestationWriteRefusals(),
	}
})
