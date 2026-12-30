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
func TestDirectSchemaRouteCensusAnswersAfterTwoInstallsAsWithNone(t *testing.T) {
	routes := map[string]bool{
		"POST /api/v2/issues/{key}/comments":                  false,
		"POST /api/v2/artifacts/{id}/comments":                false,
		"PATCH /api/v2/comments/{id}":                         false,
		"PUT /api/v2/comments/{id}/body":                      false,
		"POST /api/v2/comments/{id}/replies":                  false,
		"POST /api/v2/issues/{key}/messages":                  false,
		"POST /api/v2/agents/{session_id}/messages":           false,
		"PATCH /api/v2/messages/{id}":                         false,
		"POST /api/v2/messages/{id}/replies":                  false,
		"POST /api/v2/broadcasts":                             false,
		"POST /api/v2/definitions":                            false,
		"POST /api/v2/issues/{key}/asks":                      false,
		"POST /api/v2/artifacts/{id}/asks":                    false,
		"PATCH /api/v2/asks/{id}":                             false,
		"PUT /api/v2/asks/{id}/state":                         false,
		"PUT /api/v2/issues/{key}/decisions/{block_id}/state": false,
		"POST /api/v2/issues/{key}/results":                   false,
		"POST /api/v2/issues/{key}/result-carries":            false,
		"POST /api/v2/issues/{key}/notice-comments":           false,
		"POST /api/v2/issues/{key}/parent-approvals":          false,
		"POST /api/v2/artifacts/{id}/reviews":                 false,
		"POST /api/v2/artifacts/{id}/approval-requests":       false,
		"PUT /api/v2/issues/{key}/runs/{run}/reports":         false,
	}
	refusals := map[string]string{
		"PATCH /api/v2/asks/{id}: the reword of an answered ask":                                         "ASK_NOT_OPEN",
		"POST /api/v2/issues/{key}/asks: on a closed issue":                                              "ISSUE_CLOSED",
		"POST /api/v2/issues/{key}/asks: with two equal labels":                                          "INVALID_ASK",
		"PUT /api/v2/asks/{id}/state: the second answer of an answered ask":                              "ASK_ANSWERED",
		"POST /api/v2/artifacts/{id}/approval-requests: another summary while the human has the request": "APPROVAL_WAITS_ON_HUMAN",
	}
	notice := tourStep{
		Method: http.MethodPost, Pattern: "/issues/{key}/notice-comments", Status: http.StatusCreated,
		Setup: func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			project := projectOfKey(t, issue.Key)
			request := outageByItsDaemon(t, tour, project, map[string]any{
				"body": "A toured notice.\n\n<!-- legion-outbox:7 -->", "actor": daemonSessionOf(project),
			})
			request.Path = map[string]string{"key": issue.Key}
			return request
		},
	}
	steps, refused := 0, 0
	for _, step := range append(tourSteps(), notice) {
		if _, held := routes[step.route()]; !held {
			continue
		}
		if step.route() == "PATCH /api/v2/asks/{id}" && step.Status < http.StatusBadRequest && step.Name != "a reword" {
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
			schema := pmdoc.ServedSchema()
			checks := installAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2))
			response := tour.serve(sending)
			docs.OnTransactionSchemaCheckForTest(nil)
			if step.Status < http.StatusBadRequest {
				if response.Code != step.Status {
					t.Fatalf("the write two installs overtook answered %d %s, want %d", response.Code, response.Body.String(), step.Status)
				}
				if got := checks.Load(); got < 3 {
					t.Fatalf("the write reached %d commit checks, want a third attempt after its second install", got)
				}
				routes[step.route()] = true
				steps++
				return
			}
			wantCode, held := refusals[step.name()]
			if !held {
				t.Fatalf("no refusal is recorded for %s", step.name())
			}
			if code, _ := refusalOf(t, response); response.Code != step.Status || code != wantCode {
				t.Fatalf("refusal=%d %s, want %d %s", response.Code, response.Body.String(), step.Status, wantCode)
			}
			if got := checks.Load(); got != 0 || pmdoc.ServedSchema() != schema {
				t.Fatalf("the refused input reached %d commit checks, schema moved=%t; want no commit", got, pmdoc.ServedSchema() != schema)
			}
			awaitBackgroundWrites(t, tour.served)
			awaitRelayAndOutboxIdle(t, tour.database)
			for _, problem := range refusedWriteProblems(before, databaseFingerprint(t, tour.database), proofs, dpopProofRows(t, tour.database),
				owners, sessionOwnerRows(t, tour.database), proof, carried, tour.expectedTie(request.As.Token)) {
				t.Error(problem)
			}
			delete(refusals, step.name())
			refused++
		})
	}
	for route, reached := range routes {
		if !reached {
			t.Errorf("no existing route-tour step exercised %s at its schema commit", route)
		}
	}
	for name := range refusals {
		t.Errorf("no existing route-tour step exercised the preserved refusal %s", name)
	}
	t.Logf("exercised %d schema-dependent write arms across %d mounted routes and preserved %d pre-commit refusal arms", steps, len(routes), refused)
}
