package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

func nativeCreateProofFixtures() []createProofFixture {
	reasoningRequest := func(rig reasoningRig, body map[string]any) (*routeTour, tourRequest) {
		return &routeTour{handler: rig.handler, database: rig.database}, tourRequest{
			Path: map[string]string{"key": rig.issue},
			Body: body,
			As:   tourPerson("alice"),
		}
	}
	return []createProofFixture{
		{
			Route:   "POST /api/v1/issues/{key}/constraints",
			Variant: "standard",
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				rig := newReasoningRig(t)
				return reasoningRequest(rig, map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2"})
			},
			Status:  http.StatusCreated,
			Primary: []string{"graph_nodes"},
			Source:  "reasoning_routes_test.go: newReasoningRig; TestTheReasoningRoutesWriteEachNodeAndAnswerItsShape (standard constraint)",
		},
		{
			Route:   "POST /api/v1/issues/{key}/constraints",
			Variant: "measurement",
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				rig := newReasoningRig(t)
				return reasoningRequest(rig, map[string]any{
					"measurement": "p99 write latency", "value": "41 ms", "taken_where": "staging, 2026-11-15",
				})
			},
			Status:  http.StatusCreated,
			Primary: []string{"graph_nodes"},
			Source:  "reasoning_routes_test.go: newReasoningRig; TestTheReasoningRoutesWriteEachNodeAndAnswerItsShape (measurement constraint)",
		},
		{
			Route:   "POST /api/v1/issues/{key}/risks",
			Variant: "pre-mortem-risk-with-check",
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				rig := newReasoningRig(t)
				lens := rig.invoke(rig.requirement, graphstore.LensKindPreMortem, "alice", nil)
				return reasoningRequest(rig, map[string]any{
					"lens": lens.Address, "heading": "The migration locks the table.",
					"early_warning": "Writes queue.", "prevention": "Build the index concurrently.", "prevented_by": rig.check,
				})
			},
			Status:  http.StatusCreated,
			Primary: []string{"graph_nodes"},
			Source:  "reasoning_routes_test.go: newReasoningRig; reasoningRig.invoke; TestTheReasoningRoutesWriteEachNodeAndAnswerItsShape (risk)",
		},
		{
			Route:   "POST /api/v1/issues/{key}/lenses",
			Variant: "lens-with-findings",
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				rig := newReasoningRig(t)
				return reasoningRequest(rig, map[string]any{
					"on": rig.spec, "kind": "trade-off", "verdict": "Keep one region.",
					"findings": []string{"A second region doubles the cost.", "Failover takes minutes."},
				})
			},
			Status:  http.StatusCreated,
			Primary: []string{"graph_nodes"},
			Source:  "reasoning_routes_test.go: newReasoningRig; TestTheReasoningRoutesWriteEachNodeAndAnswerItsShape (lens and findings)",
		},
		{
			Route:   "POST /api/v1/issues/{key}/nodes/{id}/findings",
			Variant: "finding-under-lens",
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				rig := newReasoningRig(t)
				lens := rig.invoke(rig.spec, "trade-off", "alice", nil)
				tour, request := reasoningRequest(rig, map[string]any{"text": "The bill doubles too."})
				request.Path["id"] = "lens/" + lens.ID
				return tour, request
			},
			Status:  http.StatusCreated,
			Primary: []string{"graph_nodes"},
			Source:  "reasoning_routes_test.go: newReasoningRig; reasoningRig.invoke; TestTheReasoningRoutesWriteEachNodeAndAnswerItsShape (added finding)",
		},
		{
			Route:   "POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert",
			Variant: "convert-with-risks",
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				rig := newPremortemRig(t)
				tour, request := reasoningRequest(rig.reasoningRig, map[string]any{"prevented_by": rig.premortemMap(), "dry_run": false})
				request.Path["slug"] = rig.slug
				return tour, request
			},
			Status:          http.StatusOK,
			Primary:         []string{"graph_nodes"},
			Source:          "premortem_convert_test.go: newPremortemRig; premortemRig.premortemMap; reasoning_display_trees_test.go: TestAConversionsLensAndRisksCarryTheirTreesOnlyUnderTheHeader",
			NaturalIdentity: "one conversion per source artifact: ConvertPremortem returns AlreadyConverted after its moved_to tuple exists, without another lens or risk",
		},
		{
			Route:   "POST /api/v1/projects/{key}/results",
			Variant: "ci-job-attestation",
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				rig := newSpecResultsRig(t)
				return &routeTour{handler: rig.handler, database: rig.database, served: rig.served}, tourRequest{
					Path: map[string]string{"key": specResultsProject},
					Body: passOf(probeCheck),
					As:   tourCaller{Token: rig.token(nil), Broker: rig.caller},
				}
			},
			Status:  http.StatusCreated,
			Primary: []string{"spec_check_results"},
			Source:  "spec_results_test.go: newSpecResultsRig; specResultsRig.token; passOf; TestAJobsResultIsStoredAsAnAttestationOfItsRun; TestAKeyOfOneRunNeverAnswersAnotherRun",
		},
	}
}
