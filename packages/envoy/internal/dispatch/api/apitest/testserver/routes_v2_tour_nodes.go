//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

func init() { addTourSteps("nodes", nodesTourSteps) }

func nodesTourSteps() []TourStep {
	alice := TourPerson("alice")
	issueMissing := []TourMissing{{Param: "key", Value: "NOPE-9", Code: apicode.IssueNotFound}}
	nodeMissing := append(issueMissing, TourMissing{Param: "id", Value: "lens/00000000-0000-4000-8000-000000000000", Code: apicode.NotFound})
	standard := map[string]any{"standard": "WCAG 2.2 AA", "reference": "https://www.w3.org/TR/WCAG22/"}
	premortem := func(t *testing.T, tour *RouteTour, key string) issues.LensInvokedForTest {
		t.Helper()
		return apitest.DecodeBody[issues.LensInvokedForTest](t, apitest.WantStatus(t, "seed a pre-mortem for the tour",
			apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v2/issues/"+key+"/lenses",
				map[string]any{"on": "dispatch://" + key + "/spec", "kind": "pre-mortem"}, "alice"), http.StatusCreated))
	}
	propose := func(t *testing.T, tour *RouteTour, key string, lens issues.LensInvokedForTest) {
		t.Helper()
		apitest.WantStatus(t, "propose a lens for the tour", apitest.DispatchRequest(t, tour.Handler, http.MethodPut,
			"/api/v2/issues/"+key+"/nodes/"+url.PathEscape(lens.Address)+"/state", map[string]any{"state": "proposed"}, "alice"), http.StatusOK)
	}
	onLens := func(body func(lens issues.LensInvokedForTest) map[string]any) func(*testing.T, *RouteTour) TourRequest {
		return func(t *testing.T, tour *RouteTour) TourRequest {
			issue := tour.Issue(t)
			lens := premortem(t, tour, issue.Key)
			return TourRequest{Path: map[string]string{"key": issue.Key, "id": lens.Address}, Body: body(lens), As: alice}
		}
	}
	node := func(name string, body func(lens string) map[string]any) TourStep {
		return TourStep{
			Method: http.MethodPost, Pattern: "/nodes", Name: name, Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				key := tour.Issue(t).Key
				members := body(premortem(t, tour, key).Address)
				members["issue"], members["kind"] = key, name
				return TourRequest{Body: members, As: alice}
			},
		}
	}
	return []TourStep{
		node(nodes.KindConstraint, func(string) map[string]any {
			return map[string]any{"standard": "WCAG 2.2 AA", "reference": "https://www.w3.org/TR/WCAG22/"}
		}),
		node(nodes.KindLens, func(lens string) map[string]any {
			return map[string]any{"on": lens, "lens_kind": "trade-off", "findings": []string{"The queue has no bound"}}
		}),
		node(nodes.KindRisk, func(lens string) map[string]any {
			return map[string]any{"lens": lens, "heading": "The disk fills", "early_warning": "Free space falls below a tenth", "prevention": "Rotate the logs"}
		}),
		node(nodes.KindFinding, func(lens string) map[string]any {
			return map[string]any{"lens": lens, "text": "The queue has no bound"}
		}),
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/constraints", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"key": tour.Issue(t).Key}, Body: standard, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/constraints", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				apitest.WantStatus(t, "seed a constraint for the tour", apitest.DispatchRequest(t, tour.Handler, http.MethodPost,
					"/api/v2/issues/"+issue.Key+"/constraints", standard, "alice"), http.StatusCreated)
				return TourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/risks", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				return TourRequest{
					Path: map[string]string{"key": issue.Key},
					Body: map[string]any{
						"lens": premortem(t, tour, issue.Key).Address, "heading": "The disk fills",
						"early_warning": "Free space falls below a tenth", "prevention": "Rotate the logs",
					},
					As: alice,
				}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/nodes/{id}/findings", Status: http.StatusCreated,
			Setup: onLens(func(issues.LensInvokedForTest) map[string]any {
				return map[string]any{"text": "The queue has no bound"}
			}),
			Missing: nodeMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/nodes/{id}/pointers", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				first := premortem(t, tour, issue.Key)
				second := premortem(t, tour, issue.Key)
				return TourRequest{
					Path: map[string]string{"key": issue.Key, "id": second.Address},
					Body: map[string]any{"kind": "triggered_by", "action": "append", "to": first.Address},
					As:   alice,
				}
			},
			Missing: nodeMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/nodes/{id}/state", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				lens := premortem(t, tour, issue.Key)
				propose(t, tour, issue.Key, lens)
				return TourRequest{Path: map[string]string{"key": issue.Key, "id": "lens/" + lens.ID}, Body: map[string]any{"state": "settled"}, As: alice}
			},
			Missing: nodeMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/nodes/{id}/state", Name: "overtaken", Status: http.StatusOK,
			Setup:   onLens(func(issues.LensInvokedForTest) map[string]any { return map[string]any{"state": "overtaken"} }),
			Missing: nodeMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/nodes", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				propose(t, tour, issue.Key, premortem(t, tour, issue.Key))
				return TourRequest{Path: map[string]string{"key": issue.Key}, Query: url.Values{"state": {"proposed"}}, As: alice}
			},
			Missing: issueMissing,
		},
	}
}
