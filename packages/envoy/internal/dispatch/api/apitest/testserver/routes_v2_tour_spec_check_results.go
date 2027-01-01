//go:build testhooks

package testserver

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specresults"
)

func init() { addTourSteps("spec-check-results", specCheckResultsTourSteps) }

func specCheckResultsTourSteps() []TourStep {
	byAlice := func(*testing.T, *RouteTour, string) TourCaller { return TourPerson("alice") }
	projectMissing := []TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound, As: byAlice}}
	runRead := func(t *testing.T, tour *RouteTour) TourRequest {
		project := tour.Project(t)
		apitest.SeedExec(t, tour.Database, "a refused read of a run", `insert into spec_check_run_reads
			(repository, run_id, attempt, project_key, workflow_path, event, head_sha, outcome, reason_code, reason, results)
			values ($1, 7, 1, $2, $3, 'push', $4, 'refused', 'CALLER_NOT_THE_SHAPE', 'The caller holds one job.', 0)`,
			"tour/spec-"+uuid.NewString()[:8], project, apitest.SpecResultsWorkflowPath, apitest.SpecResultsCommit)
		return TourRequest{Path: map[string]string{"key": project}, Query: url.Values{"commit": {apitest.SpecResultsCommit}}, As: TourPerson("alice")}
	}
	return []TourStep{
		{
			Method: http.MethodPost, Pattern: "/projects/{key}/spec-check-results", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return tour.SpecRun(t, apitest.NewSpecGitHub(), apitest.SpecResultsCommit)
			},
			Missing: []TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectScope}},
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/spec-check-results", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				write := tour.SpecRun(t, apitest.NewSpecGitHub(), apitest.SpecResultsCommit)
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
// recordedAt is the commit at which Dispatch's CI record holds the run's check run, "" for no record of it.
func (tour *RouteTour) SpecRun(t *testing.T, github *apitest.SpecGitHub, recordedAt string) TourRequest {
	t.Helper()
	project, repository := tour.Project(t), "tour/spec-"+uuid.NewString()[:8]
	apitest.SeedExec(t, tour.Database, "the run's default repository", `update projects set default_repo = $2 where key = $1`, project, repository)
	checkRun := apitest.SpecResultCheckRun(apitest.SpecResultsCheckRun+int64(tour.Keys.Add(1)), "go-checks", recordedAt)
	checkRun.Repo = repository
	if recordedAt != "" {
		cieventstest.New(t, tour.Database.Pool).Runs(checkRun)
	}
	reads := []string{
		"/installation", "/git/trees/" + apitest.SpecResultsCommit + ":" + specresults.Dir, "/contents/" + apitest.SpecResultsWorkflowPath,
	}
	for name := range github.Files[apitest.SpecResultsCommit] {
		reads = append(reads, "/git/blobs/blob-"+apitest.SpecResultsCommit+"-"+name)
	}
	answers := github.Handler(t)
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
	answer.CI.CheckRunID = strconv.FormatInt(checkRun.ID, 10)
	answer.CI.WorkflowRef = repository + "/" + apitest.SpecResultsWorkflowPath + "@refs/heads/topic"
	tour.BrokerSays(token, answer)
	return TourRequest{
		Path: map[string]string{"key": project}, Body: apitest.PassOf(apitest.ProbeCheck),
		As: TourCaller{Token: token, Broker: caller},
	}
}
