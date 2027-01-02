//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func init() { addTourSteps("results", resultsTourSteps) }

func resultsTourSteps() []TourStep {
	lists := func(parameters url.Values) func(*testing.T, *RouteTour) TourRequest {
		return func(t *testing.T, tour *RouteTour) TourRequest {
			issue := tour.Issue(t)
			tour.Result(t, issue)
			query := url.Values{"issue": {issue.Key}}
			for name, values := range parameters {
				query[name] = values
			}
			return TourRequest{Query: query, As: TourPerson("alice")}
		}
	}
	reads := func(query url.Values) func(*testing.T, *RouteTour) TourRequest {
		return func(t *testing.T, tour *RouteTour) TourRequest {
			return TourRequest{Path: map[string]string{"id": tour.Result(t, tour.Issue(t))}, Query: query, As: TourPerson("alice")}
		}
	}
	missing := []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.ResultNotFound}}
	return []TourStep{
		{Method: http.MethodGet, Pattern: "/results", Status: http.StatusOK, Setup: lists(nil)},
		{
			Method: http.MethodGet, Pattern: "/results", Name: "with the standing of each row", Status: http.StatusOK,
			Setup: lists(url.Values{"include": {"standing"}}),
		},
		{Method: http.MethodGet, Pattern: "/results/{id}", Status: http.StatusOK, Setup: reads(nil), Missing: missing},
		{
			Method: http.MethodGet, Pattern: "/results/{id}", Name: "with its standing", Status: http.StatusOK,
			Setup: reads(url.Values{"include": {"standing"}}), Missing: missing,
		},
		{
			Method: http.MethodPatch, Pattern: "/results/{id}", Name: "retracted", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{
					Path: map[string]string{"id": tour.Result(t, tour.Issue(t))},
					Body: map[string]any{"retracted": true, "reason": "The tour ran it at the wrong commit."}, As: TourPerson("alice"),
				}
			},
			Missing: missing,
		},
		{
			Method: http.MethodPatch, Pattern: "/results/{id}", Name: "in the place of an earlier one", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				later, earlier := tour.MeasuredAgain(t)
				return TourRequest{
					Path: map[string]string{"id": later},
					Body: apitest.SupersessionBody(earlier, "A clean environment confirmed the outcome."), As: TourPerson("alice"),
				}
			},
			Missing: missing,
		},
	}
}

// MeasuredAgain records two results of one check at one commit of a branch that GitHub knows.
func (tour *RouteTour) MeasuredAgain(t *testing.T) (later, earlier string) {
	t.Helper()
	issue := tour.Issue(t)
	repo := tour.ArchitectureRepo(t)
	project, _, _ := strings.Cut(issue.Key, "-")
	SetDefaultRepository(t, tour.Handler, project, repo)
	tour.Github.Answer(http.MethodGet, "/repos/"+repo+"/commits/"+apitest.ShaOne, func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, map[string]string{"sha": apitest.ShaOne})
	})
	tour.IssueDocument(t, issue.Key, "verification.md", apitest.TourChecks)
	first := apitest.RecordBranchResultAsPerson(t, tour.Handler, issue.Key, "bob",
		apitest.ResultBody("k1", "pass", apitest.ShaOne, map[string]any{"run_branch": "main"}))
	second := apitest.RecordBranchResultAsPerson(t, tour.Handler, issue.Key, "bob",
		apitest.ResultBody("k1", "pass", apitest.ShaOne, map[string]any{"run_branch": "main", "observed": "The replay also passed."}))
	return second.ID, first.ID
}
