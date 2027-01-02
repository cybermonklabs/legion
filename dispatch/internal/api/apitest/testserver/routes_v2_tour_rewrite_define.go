//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
)

func init() { addTourSteps("rewrite-define", rewriteDefineTourSteps) }

func rewriteDefineTourSteps() []TourStep {
	alice := TourPerson("alice")
	return []TourStep{
		{
			Method: http.MethodPut, Pattern: "/asks/{id}/rewrite", Status: http.StatusAccepted,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{
					Path: map[string]string{"id": tour.Ask(t, tour.Issue(t))},
					Body: map[string]any{"instructions": "Make it shorter."}, As: alice,
				}
			},
			Missing:           []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.AskNotFound}},
			RefusesUndeclared: true, UndeclaredCode: apicode.InvalidInput,
		},
		{
			Method: http.MethodGet, Pattern: "/asks/{id}/rewrite", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"id": tour.Ask(t, tour.Issue(t))}, As: alice}
			},
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.AskNotFound}},
		},
		{
			Method: http.MethodPost, Pattern: "/asks/{id}/rewrites", Status: http.StatusAccepted,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"id": tour.Ask(t, tour.Issue(t))}, As: alice}
			},
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.NotFound}},
		},
		{
			Method: http.MethodPost, Pattern: "/asks/{id}/instructed-rewrites", Status: http.StatusAccepted,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{
					Path: map[string]string{"id": tour.Ask(t, tour.Issue(t))},
					Body: map[string]any{"instructions": "Make it shorter."}, As: alice,
				}
			},
			Missing:           []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.NotFound}},
			RefusesUndeclared: true,
		},
		{
			Method: http.MethodGet, Pattern: "/asks/{id}/rewrites/stream", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"id": tour.Ask(t, tour.Issue(t))}, As: alice}
			},
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.NotFound}},
		},
		{
			Method: http.MethodPost, Pattern: "/definitions", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Body: map[string]any{"ask_id": tour.Ask(t, tour.Issue(t)), "words": []string{"tour"}}, As: alice}
			},
			ReplayMoves: []string{"state", "definitions", "failure", "calls"},
		},
		{
			Method: http.MethodGet, Pattern: "/definitions", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				tour.definition(t)
				return TourRequest{As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/definitions/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"id": tour.definition(t)}, As: alice}
			},
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.DefinitionNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/definitions/{id}/stream", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"id": tour.definition(t)}, As: alice}
			},
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.DefinitionNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/me/definitions", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				tour.definition(t)
				return TourRequest{As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/words", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				tour.definition(t)
				return TourRequest{Query: url.Values{"reader": {"alice"}}, As: alice}
			},
		},
	}
}

func (tour *RouteTour) definition(t *testing.T) string {
	t.Helper()
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v2/definitions", map[string]any{
		"ask_id": tour.Ask(t, tour.Issue(t)), "words": []string{"tour"},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("define the tour's words: %d %s", created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, created).ID
}
