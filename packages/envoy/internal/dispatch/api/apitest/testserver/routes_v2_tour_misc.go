//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	apisearch "github.com/sjawhar/envoy/internal/dispatch/api/search"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func (tour *RouteTour) GoingRequest(t *testing.T) string {
	t.Helper()
	return tour.GoingRequestOf(t, TourPerson("alice"))
}

func (tour *RouteTour) GoingRequestOf(t *testing.T, asker TourCaller) string {
	t.Helper()
	created := tour.Send(t, tour.RequireMounted(t, http.MethodPost, "/going-requests"), TourRequest{
		Body: map[string]any{"words": "Where does the tour end?"}, As: asker,
	}, "")
	if created.Code != http.StatusCreated {
		t.Fatalf("ask a question: %d %s", created.Code, created.Body.String())
	}
	AwaitBackgroundWrites(t, tour.Served)
	return apitest.DecodeBody[going.GoingRequestForTest](t, created).ID
}

func (tour *RouteTour) GoingRun(t *testing.T) string {
	t.Helper()
	created := tour.Send(t, tour.RequireMounted(t, http.MethodPost, "/going-runs"), TourRequest{
		Body: map[string]string{"words": "Where does the tour end?"},
		As:   TourBearer(tour.PersonToken),
	}, "")
	if created.Code != http.StatusCreated {
		t.Fatalf("create tour run: %d %s", created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct{ ID string }](t, created).ID
}

func CommandTourRun(ended bool) func(*testing.T, RegisterServer) (*RouteTour, TourRequest) {
	return func(t *testing.T, register RegisterServer) (*RouteTour, TourRequest) {
		t.Helper()
		w := NewCookieCommandWitnessOn(t, TestServerOptions{Store: storetest.Open(t), TestHooks: true, Register: register})
		issue := CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original tour title")
		path, client := w.Propose(t, "Rename the issue on the tour", apitest.E4Rename(t, issue, "Approved tour title"))
		plan := w.ReadPlan(t, path)
		ticked := true
		request := TourRequest{
			Path: map[string]string{"id": plan.Run},
			As:   TourCaller{Cookie: w.AliceCookie},
			Body: going.GoingReviewInputForTest{Decision: "approve", Plan: plan.Number, Version: plan.Version,
				Rows: []goingplan.Tick{{Row: 0, Tick: &ticked}}},
		}
		if ended {
			approved := w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true})
			apitest.RequireCommandStatus(t, "approve the tour's plan before reversal", approved, http.StatusOK)
			apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
			request.Body = nil
		}
		return &RouteTour{Handler: w.Handler, Database: w.Db, Served: w.Server, Routes: tourRouteIndex(w.Server)}, request
	}
}

func (tour *RouteTour) SearchRecord(t *testing.T) (string, displaymodel.SearchResult) {
	t.Helper()
	issue := tour.Issue(t)
	response := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v2/search-results?q="+issue.Key, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("search for the issue %s: %d %s", issue.Key, response.Code, response.Body.String())
	}
	answer := apitest.DecodeBody[apisearch.SearchResultsV2ForTest](t, response)
	if answer.SearchID == "" || len(answer.Items) == 0 || answer.Items[0].ID != issue.Key {
		t.Fatalf("the search for the issue %s answered search_id %q and %d hits, want an id and the issue first: %.500s", issue.Key, answer.SearchID, len(answer.Items), response.Body.String())
	}
	AwaitBackgroundWrites(t, tour.Served)
	return answer.SearchID, answer.Items[0]
}
