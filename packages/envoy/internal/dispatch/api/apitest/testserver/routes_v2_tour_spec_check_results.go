//go:build testhooks

package testserver

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

func init() { addTourSteps("spec-check-results", specCheckResultsTourSteps) }

func specCheckResultsTourSteps() []TourStep {
	byAlice := func(*testing.T, *RouteTour, string) TourCaller { return TourPerson("alice") }
	projectMissing := []TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound, As: byAlice}}
	runRead := func(t *testing.T, tour *RouteTour) TourRequest {
		project := tour.Project(t)
		if _, err := specresults.RefuseRead(t.Context(), tour.Database.Pool, specresults.RunRead{
			RunKey:  specresults.RunKey{Repository: "tour/spec-" + uuid.NewString()[:8], RunID: 7, Attempt: 1},
			Project: project, WorkflowPath: apitest.SpecResultsWorkflowPath, Event: "push", HeadSHA: apitest.SpecResultsCommit,
		}, "CALLER_NOT_THE_SHAPE", "The caller holds one job."); err != nil {
			t.Fatalf("record a refused read of a run: %v", err)
		}
		return TourRequest{Path: map[string]string{"key": project}, Query: url.Values{"commit": {apitest.SpecResultsCommit}}, As: TourPerson("alice")}
	}
	return []TourStep{
		{
			Method: http.MethodPost, Pattern: "/projects/{key}/spec-check-results", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return tour.SpecRun(t, apitest.NewSpecGitHub())
			},
			Missing: []TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectScope}},
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/spec-check-results", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				write := tour.SpecRun(t, apitest.NewSpecGitHub())
				if written := tour.Send(t, tour.RequireMounted(t, http.MethodPost, "/projects/{key}/spec-check-results"), write, ""); written.Code != http.StatusCreated {
					t.Fatalf("write a result: %d %s", written.Code, written.Body.String())
				}
				return TourRequest{Path: write.Path, Query: url.Values{"commit": {apitest.SpecResultsCommit}}, As: TourPerson("alice")}
			},
			Missing: projectMissing,
		},
		{Method: http.MethodGet, Pattern: "/projects/{key}/spec-check-run-reads", Status: http.StatusOK, Setup: runRead, Missing: projectMissing},
	}
}

// SpecRun is a CI run's write of a passing result to a project of its own, whose default repository is the run's
// and answers as github. The repository is new because the server keeps each read of GitHub that succeeded.
func (tour *RouteTour) SpecRun(t *testing.T, github *apitest.SpecGitHub) TourRequest {
	t.Helper()
	project, repository := tour.Project(t), "tour/spec-"+uuid.NewString()[:8]
	apitest.SeedExec(t, tour.Database, "the run's default repository", `update projects set default_repo = $2 where key = $1`, project, repository)
	reads := []string{
		"/installation", fmt.Sprintf("/check-runs/%d", apitest.SpecResultsCheckRun),
		"/git/trees/" + apitest.SpecResultsCommit + ":" + specresults.Dir, "/contents/" + apitest.SpecResultsWorkflowPath,
	}
	for name := range github.Files[apitest.SpecResultsCommit] {
		reads = append(reads, "/git/blobs/blob-"+apitest.SpecResultsCommit+"-"+name)
	}
	answers := github.Handler()
	for _, read := range reads {
		tour.Github.Answer(http.MethodGet, "/repos/"+repository+read, answers.ServeHTTP)
	}
	tour.Github.Answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", apitest.TourInstallation),
		apitest.TourGitHubJSON(t, http.StatusCreated, map[string]any{"token": "ghs_tour", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)}))

	caller := NewBrokerCaller(t)
	token := "a-tour-results-token-" + uuid.NewString()
	answer := apitest.ResultsOnlyToken(caller.Jkt, project)
	answer.Session = "ci-results:" + repository + "/" + apitest.SpecResultsWorkflowPath
	answer.CI.Repository = repository
	answer.CI.WorkflowRef = repository + "/" + apitest.SpecResultsWorkflowPath + "@refs/heads/topic"
	tour.BrokerSays(token, answer)
	return TourRequest{
		Path: map[string]string{"key": project}, Body: apitest.PassOf(apitest.ProbeCheck),
		As: TourCaller{Token: token, Broker: caller},
	}
}
