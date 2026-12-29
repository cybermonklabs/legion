//go:build testhooks

package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestDirectSchemaRouteCensusCommitsNothingAfterTwoMoves(t *testing.T) {
	routes := map[string]bool{
		"POST /api/v2/issues/{key}/comments": false,
		"POST /api/v2/artifacts/{id}/comments": false,
		"PATCH /api/v2/comments/{id}": false,
		"PUT /api/v2/comments/{id}/body": false,
		"POST /api/v2/comments/{id}/replies": false,
		"POST /api/v2/issues/{key}/messages": false,
		"POST /api/v2/agents/{session_id}/messages": false,
		"PATCH /api/v2/messages/{id}": false,
		"POST /api/v2/messages/{id}/replies": false,
		"POST /api/v2/broadcasts": false,
		"POST /api/v2/definitions": false,
		"POST /api/v2/issues/{key}/asks": false,
		"POST /api/v2/artifacts/{id}/asks": false,
		"PATCH /api/v2/asks/{id}": false,
		"PUT /api/v2/asks/{id}/state": false,
		"PUT /api/v2/issues/{key}/decisions/{block_id}/state": false,
		"POST /api/v2/issues/{key}/results": false,
		"POST /api/v2/issues/{key}/result-carries": false,
		"PUT /api/v2/issues/{key}/runs/{run}/report": false,
	}
	steps := 0
	for _, step := range tourSteps() {
		if _, held := routes[step.route()]; !held {
			continue
		}
		if step.route() == "PATCH /api/v2/asks/{id}" && step.Name != "a reword" {
			continue
		}
		t.Run(step.name(), func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			tour := newRouteTour(t)
			route := tour.stepRoute(t, step)
			tour, request := step.setup(t, tour)
			awaitBackgroundWrites(t, tour.served)
			awaitSettledDocuments(t, tour.database)
			awaitRelayAndOutboxIdle(t, tour.database)
			if _, err := tour.database.Pool.Exec(t.Context(), `update agent_tokens set last_used_at = now()`); err != nil {
				t.Fatal(err)
			}
			sending := tour.request(t, route, request, "")
			proof, carried := dpopProofOf(t, sending)
			before := databaseFingerprint(t, tour.database)
			proofs, owners := dpopProofRows(t, tour.database), sessionOwnerRows(t, tour.database)
			checks := installAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2))
			response := tour.serve(sending)
			docs.OnTransactionSchemaCheckForTest(nil)
			if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "DOC_SERVICE_UNAVAILABLE" {
				t.Fatalf("schema refusal=%d %s, want 503 DOC_SERVICE_UNAVAILABLE", response.Code, response.Body.String())
			}
			if *checks != 2 {
				t.Fatalf("the write reached %d commit checks, want both schema-dependent attempts", *checks)
			}
			awaitBackgroundWrites(t, tour.served)
			awaitRelayAndOutboxIdle(t, tour.database)
			for _, problem := range refusedWriteProblems(before, databaseFingerprint(t, tour.database), proofs, dpopProofRows(t, tour.database),
				owners, sessionOwnerRows(t, tour.database), proof, carried, tour.expectedTie(request.As.Token)) {
				t.Error(problem)
			}
			routes[step.route()] = true
			steps++
		})
	}
	for route, reached := range routes {
		if !reached {
			t.Errorf("no existing route-tour step exercised %s at its schema commit", route)
		}
	}
	t.Logf("exercised %d schema-dependent write arms across %d mounted routes", steps, len(routes))
}
