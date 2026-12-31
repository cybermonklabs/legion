//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func init() { addTourSteps("rewrite-define", rewriteDefineTourSteps) }

func rewriteDefineTourSteps() []TourStep {
	alice := TourPerson("alice")
	return []TourStep{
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
				defining, defined := tour.definition(t), tour.definedDefinition(t)
				return TourRequest{As: alice, Holds: TourHoldsAll(
					TourHoldsItem("items", "id", defining), TourHoldsItem("items", "id", defined),
				)}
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
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/definitions", map[string]any{
		"ask_id": tour.Ask(t, tour.Issue(t)), "words": []string{"tour"},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("define the tour's words: %d %s", created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, created).ID
}

// definedDefinition makes a definition of alice's and waits until the stand-in model has defined it.
func (tour *RouteTour) definedDefinition(t *testing.T) string {
	t.Helper()
	id := tour.definition(t)
	read := tour.RequireMounted(t, http.MethodGet, "/definitions/{id}")
	settled := apitest.AwaitSettledOn(t, "definition "+id+" to settle", func() (string, bool) {
		answer := tour.Send(t, read, TourRequest{Path: map[string]string{"id": id}, As: TourPerson("alice")}, "")
		if answer.Code != http.StatusOK {
			t.Fatalf("read definition %s: %d %s", id, answer.Code, answer.Body.String())
		}
		state, _ := tourMember(t, answer, "state").(string)
		return state, state != "defining"
	})
	if settled != "defined" {
		t.Fatalf("definition %s settled %q, want defined", id, settled)
	}
	return id
}
