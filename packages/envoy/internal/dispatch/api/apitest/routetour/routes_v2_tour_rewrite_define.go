//go:build testhooks

package routetour

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func init() { addTourSteps("rewrite-define", rewriteDefineTourSteps) }

func rewriteDefineTourSteps() []testserver.TourStep {
	alice := testserver.TourPerson("alice")
	return []testserver.TourStep{
		{
			Method: http.MethodPut, Pattern: "/asks/{id}/rewrite", Status: http.StatusAccepted,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{
					Path: map[string]string{"id": tour.Ask(t, tour.Issue(t))},
					Body: map[string]any{"instructions": "Make it shorter."}, As: alice,
				}
			},
			Missing:           []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.AskNotFound}},
			RefusesUndeclared: true, UndeclaredCode: apicode.InvalidInput,
		},
		{
			Method: http.MethodGet, Pattern: "/asks/{id}/rewrite", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Path: map[string]string{"id": tour.Ask(t, tour.Issue(t))}, As: alice}
			},
			Missing: []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.AskNotFound}},
		},
		{
			Method: http.MethodPost, Pattern: "/asks/{id}/rewrites", Status: http.StatusAccepted,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Path: map[string]string{"id": tour.Ask(t, tour.Issue(t))}, As: alice}
			},
			Missing: []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.NotFound}},
		},
		{
			Method: http.MethodPost, Pattern: "/asks/{id}/instructed-rewrites", Status: http.StatusAccepted,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{
					Path: map[string]string{"id": tour.Ask(t, tour.Issue(t))},
					Body: map[string]any{"instructions": "Make it shorter."}, As: alice,
				}
			},
			Missing:           []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.NotFound}},
			RefusesUndeclared: true,
		},
		{
			Method: http.MethodGet, Pattern: "/asks/{id}/rewrites/stream", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Path: map[string]string{"id": tour.Ask(t, tour.Issue(t))}, As: alice}
			},
			Missing: []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.NotFound}},
		},
		{
			Method: http.MethodPost, Pattern: "/definitions", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Body: map[string]any{"ask_id": tour.Ask(t, tour.Issue(t)), "words": []string{"tour"}}, As: alice}
			},
			ReplayMoves: []string{"state", "definitions", "failure", "calls"},
		},
		{
			Method: http.MethodGet, Pattern: "/definitions", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				tour.Definition(t)
				return testserver.TourRequest{As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/definitions/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Path: map[string]string{"id": tour.Definition(t)}, As: alice}
			},
			Missing: []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.DefinitionNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/definitions/{id}/stream", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Path: map[string]string{"id": tour.Definition(t)}, As: alice}
			},
			Missing: []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.DefinitionNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/me/definitions", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				tour.Definition(t)
				return testserver.TourRequest{As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/words", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				tour.Definition(t)
				return testserver.TourRequest{Query: url.Values{"reader": {"alice"}}, As: alice}
			},
		},
	}
}
