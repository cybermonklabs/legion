//go:build testhooks

package routetour

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func init() { addTourSteps("spec-check-results", specCheckResultsTourSteps) }

func specCheckResultsTourSteps() []testserver.TourStep {
	byAlice := func(*testing.T, *testserver.RouteTour, string) testserver.TourCaller {
		return testserver.TourPerson("alice")
	}
	projectMissing := []testserver.TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound, As: byAlice}}
	runRead := func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
		project := tour.Project(t)
		apitest.SeedExec(t, tour.Database, "a refused read of a run", `insert into spec_check_run_reads
			(repository, run_id, attempt, project_key, workflow_path, event, head_sha, outcome, reason_code, reason, results)
			values ($1, 7, 1, $2, $3, 'push', $4, 'refused', 'CALLER_NOT_THE_SHAPE', 'The caller holds one job.', 0)`,
			"tour/spec-"+uuid.NewString()[:8], project, apitest.SpecResultsWorkflowPath, apitest.SpecResultsCommit)
		return testserver.TourRequest{Path: map[string]string{"key": project}, Query: url.Values{"commit": {apitest.SpecResultsCommit}}, As: testserver.TourPerson("alice")}
	}
	return []testserver.TourStep{
		{
			Method: http.MethodPost, Pattern: "/projects/{key}/spec-check-results", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return tour.SpecRun(t, apitest.NewSpecGitHub(), apitest.SpecResultsCommit)
			},
			Missing: []testserver.TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectScope}},
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/spec-check-results", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				write := tour.SpecRun(t, apitest.NewSpecGitHub(), apitest.SpecResultsCommit)
				if written := tour.Send(t, tour.RequireMounted(t, http.MethodPost, "/projects/{key}/spec-check-results"), write, ""); written.Code != http.StatusCreated {
					t.Fatalf("write a result: %d %s", written.Code, written.Body.String())
				}
				return testserver.TourRequest{Path: write.Path, Query: url.Values{"commit": {apitest.SpecResultsCommit}}, As: testserver.TourPerson("alice")}
			},
			Missing: projectMissing,
		},
		{Method: http.MethodGet, Pattern: "/projects/{key}/spec-check-run-reads", Status: http.StatusOK, Setup: runRead, Missing: projectMissing},
	}
}
