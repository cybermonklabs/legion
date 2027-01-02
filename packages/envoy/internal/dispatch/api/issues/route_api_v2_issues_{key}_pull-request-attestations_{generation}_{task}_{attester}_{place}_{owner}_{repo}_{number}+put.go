package issues

import (
	"net/http"

	legionops "github.com/sjawhar/envoy/dispatchops/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}", Caller: routing.Caller{Kind: routing.CallerLegionDaemon, Record: "an attestation record"}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, FullMembersOnly: true,
		Description: legionops.AttestPullRequest.Huma.Description,
		Handler:     (&Server{Server: s}).putIssuePullRequestAttestation,
		Resource:    "pull-request-attestations", Kind: routing.KindItem, Key: "{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: attestationInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.AttestationRecord{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		GoingExempt: goingWriteLegionRecord,
		Refusals:    attestationWriteRefusals(),
	}
})
