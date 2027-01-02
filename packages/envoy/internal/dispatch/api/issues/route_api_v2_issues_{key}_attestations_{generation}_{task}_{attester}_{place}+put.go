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
		Method: http.MethodPut, Pattern: "/issues/{key}/attestations/{generation}/{task}/{attester}/{place}", Caller: routing.Caller{Kind: routing.CallerLegionDaemon, Record: "an attestation record"},
		Sight: routing.SightPath, FullMembersOnly: true,
		Description: legionops.Attest.Huma.Description,
		Handler:     (&Server{Server: s}).putIssueAttestation,
		GoingExempt: goingWriteLegionRecord,
		Resource:    "attestations", Kind: routing.KindItem, Key: "{generation}/{task}/{attester}/{place}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: attestationInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.AttestationRecord{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Refusals: attestationWriteRefusals(),
	}
})
