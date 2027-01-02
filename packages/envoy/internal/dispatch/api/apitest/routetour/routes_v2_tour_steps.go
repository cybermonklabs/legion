//go:build testhooks

package routetour

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func init() { addTourSteps("steps", stepsTourSteps) }

func stepsTourSteps() []testserver.TourStep {
	issueMissing := testserver.TourMissing{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}
	return []testserver.TourStep{
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/step-tasks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				tour.WriteTwoTasks(t, issue)
				return testserver.TourRequest{Path: map[string]string{"key": issue.Key}, As: testserver.TourPerson("alice")}
			},
			Missing: []testserver.TourMissing{issueMissing},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/runs", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				tour.WriteTwoTasks(t, issue)
				return testserver.TourRequest{Path: map[string]string{"key": issue.Key}, As: testserver.TourPerson("alice")}
			},
			Missing: []testserver.TourMissing{issueMissing},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/steps", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				tour.WriteStep(t, issue, uuid.NewString(), apitest.TourStepStart())
				return testserver.TourRequest{Path: map[string]string{"key": issue.Key}, As: testserver.TourPerson("alice")}
			},
			Missing: []testserver.TourMissing{issueMissing},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				run := uuid.NewString()
				tour.WriteStep(t, issue, run, apitest.TourStepStart())
				return testserver.StepWriteOf(issue, run, apitest.TourStepEnd())
			},
			Missing: []testserver.TourMissing{issueMissing, {Param: "id", Value: uuid.NewString(), Code: apicode.StepNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/rating", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				run := uuid.NewString()
				tour.WriteStep(t, issue, run, apitest.TourRetroStart())
				return testserver.StepWriteOf(issue, run, apitest.TourRating())
			},
			Missing: []testserver.TourMissing{issueMissing, {Param: "id", Value: uuid.NewString(), Code: apicode.StepNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/experiment", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				run := uuid.NewString()
				tour.WriteStep(t, issue, run, apitest.TourStepStart())
				return testserver.StepWriteOf(issue, run, apitest.TourExperiment())
			},
			Missing: []testserver.TourMissing{issueMissing, {Param: "id", Value: uuid.NewString(), Code: apicode.StepNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/commit-set", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				run := uuid.NewString()
				tour.WriteStep(t, issue, run, apitest.TourStepStart())
				return testserver.StepWriteOf(issue, run, apitest.TourCommits())
			},
			Missing: []testserver.TourMissing{issueMissing, {Param: "id", Value: uuid.NewString(), Code: apicode.StepNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/plans/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.StepWriteOf(tour.Issue(t), uuid.NewString(), apitest.TourDefaultPlan())
			},
			Missing: []testserver.TourMissing{issueMissing},
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/plans", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				tour.WritePlan(t, issue, uuid.NewString(), apitest.TourDefaultPlan())
				apitest.CloseIssue(t, tour.Handler, issue.Key)
				return testserver.TourRequest{Path: map[string]string{"key": tour.ProjectOf(t, issue)}, As: testserver.TourPerson("alice")}
			},
			Missing: []testserver.TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/attestations/{generation}/{task}/{attester}/{place}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return attestationWriteOf(tour.Issue(t))
			},
			Missing: []testserver.TourMissing{issueMissing},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				request := attestationWriteOf(tour.Issue(t))
				request.Path["owner"], request.Path["repo"], request.Path["number"] = "acme", "widgets", "12"
				return request
			},
			Missing: []testserver.TourMissing{issueMissing},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/attestations", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				route := tour.StepRoute(t, testserver.TourStep{Method: http.MethodPut, Pattern: "/issues/{key}/attestations/{generation}/{task}/{attester}/{place}"})
				if written := tour.Send(t, route, attestationWriteOf(issue), ""); written.Code != http.StatusOK {
					t.Fatalf("write an attestation of %s: %d %s", issue.Key, written.Code, written.Body.String())
				}
				return testserver.TourRequest{Path: map[string]string{"key": issue.Key}, As: testserver.TourPerson("alice")}
			},
			Missing: []testserver.TourMissing{issueMissing},
		},
	}
}

func attestationWriteOf(issue apitest.TourIssue) testserver.TourRequest {
	return testserver.TourRequest{
		Path: map[string]string{"key": issue.Key, "generation": "1", "task": "default", "attester": "default", "place": "3"},
		Body: map[string]any{
			"actor": map[string]any{"kind": "session", "id": core.LegionDaemonSessionOfForTest(issue.Key)},
			"step":  uuid.NewString(), "entry": 1, "attempt": 0, "source_head": apitest.HeadX, "read_head": apitest.HeadX, "verdict": "pass",
		},
		As: testserver.TourBearer("agent-token"),
	}
}
