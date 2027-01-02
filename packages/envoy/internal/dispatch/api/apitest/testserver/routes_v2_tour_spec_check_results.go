//go:build testhooks

package testserver

import (
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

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
