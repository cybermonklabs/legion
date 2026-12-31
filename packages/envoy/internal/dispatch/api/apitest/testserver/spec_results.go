//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type SpecResultsRig struct {
	*BrokerTokenRig
	Github *apitest.SpecGitHub
	CI     *cieventstest.Writer
	Caller *BrokerCaller
	tokens int
}

func NewSpecResultsRig(t *testing.T) *SpecResultsRig {
	t.Helper()
	return NewSpecResultsRigOn(t, TestServerOptions{})
}

func NewSpecResultsRigOn(t *testing.T, serving TestServerOptions, adjust ...func(*apitest.SpecGitHub)) *SpecResultsRig {
	t.Helper()
	github := &apitest.SpecGitHub{
		Files:     map[string]map[string]string{apitest.SpecResultsCommit: apitest.SpecResultsFiles},
		Workflows: map[string]map[string]string{apitest.SpecResultsCommit: {apitest.SpecResultsWorkflowPath: apitest.SpecResultsWorkflow}},
	}
	for _, change := range adjust {
		change(github)
	}
	pemText := apitest.FixtureAppPEM(t)
	serving.App = &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText}
	serving.GithubAPIBase = github.Serve(t)
	rig := NewBrokerTokenRigOn(t, serving)
	for _, project := range []string{apitest.SpecResultsProject, "OTHER"} {
		if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}); created.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, created.Code, created.Body.String())
		}
	}
	if set := rig.AsPerson(t, http.MethodPut, "/api/v1/projects/"+apitest.SpecResultsProject+"/default-repository", map[string]any{"repo": apitest.SpecResultsRepository}); set.Code != http.StatusOK {
		t.Fatalf("set %s's default repository to %s: status=%d body=%s", apitest.SpecResultsProject, apitest.SpecResultsRepository, set.Code, set.Body.String())
	}
	ci := cieventstest.New(t, rig.Database.Pool)
	ci.Runs(apitest.SpecResultCheckRun(apitest.SpecResultsCheckRun, "go-checks", apitest.SpecResultsCommit))
	return &SpecResultsRig{BrokerTokenRig: rig, Github: github, CI: ci, Caller: NewBrokerCaller(t)}
}

func (r *SpecResultsRig) Token(change func(*ciphertoken.Introspection)) string {
	r.tokens++
	token := fmt.Sprintf("a-results-token-%d", r.tokens)
	answer := apitest.ResultsOnlyToken(r.Caller.Jkt, apitest.SpecResultsProject)
	if change != nil {
		change(&answer)
	}
	r.Broker.Says(token, answer)
	return token
}

func (r *SpecResultsRig) Post(t *testing.T, project, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return r.Serve(r.Caller.Presenting(t, http.MethodPost, "/api/v1/projects/"+project+"/results", token, body))
}

func (r *SpecResultsRig) getResults(t *testing.T, project, commit, check string) (string, *httptest.ResponseRecorder) {
	t.Helper()
	path := "/api/v1/projects/" + project + "/results?commit=" + commit
	if check != "" {
		path += "&check=" + check
	}
	response := r.AsPerson(t, http.MethodGet, path, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
	}
	return path, response
}

func (r *SpecResultsRig) Read(t *testing.T, commit, check string) []model.SpecCheckResult {
	t.Helper()
	_, response := r.getResults(t, apitest.SpecResultsProject, commit, check)
	return apitest.DecodeBody[struct {
		Results []model.SpecCheckResult `json:"results"`
	}](t, response).Results
}

func (r *SpecResultsRig) Stored(t *testing.T) int {
	t.Helper()
	var count int
	if err := r.Database.Pool.QueryRow(context.Background(), `select count(*) from spec_check_results`).Scan(&count); err != nil {
		t.Fatalf("count spec_check_results: %v", err)
	}
	return count
}

func (r *SpecResultsRig) RefusedWith(t *testing.T, response *httptest.ResponseRecorder, status int, code string) apitest.RefusalAnswer {
	t.Helper()
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
	if response.Code != status || refusal.Code != code {
		t.Fatalf("status=%d body=%s, want %d %s", response.Code, response.Body.String(), status, code)
	}
	if held := r.Stored(t); held != 0 {
		t.Fatalf("the refused write left %d results, want none", held)
	}
	return refusal
}

func (r *SpecResultsRig) CheckRunNamed(id int64, name string) string {
	r.CI.Runs(apitest.SpecResultCheckRun(id, name, apitest.SpecResultsCommit))
	return r.Token(func(answer *ciphertoken.Introspection) { answer.CI.CheckRunID = fmt.Sprint(id) })
}

func (r *SpecResultsRig) WorkflowsAsked() []string {
	r.Github.Mu.Lock()
	defer r.Github.Mu.Unlock()
	return slices.Clone(r.Github.WorkflowsAsked)
}

func (r *SpecResultsRig) ReadWhole(t *testing.T, project, commit, check string) (map[string]json.RawMessage, []model.SpecCheckResult, []apitest.WireRunRead) {
	t.Helper()
	path, response := r.getResults(t, project, commit, check)
	members := apitest.DecodeBody[map[string]json.RawMessage](t, response)
	var results []model.SpecCheckResult
	var reads []apitest.WireRunRead
	for _, member := range []struct {
		raw  json.RawMessage
		into any
	}{{members["results"], &results}, {members["run_reads"], &reads}} {
		if err := json.Unmarshal(member.raw, member.into); err != nil {
			t.Fatalf("GET %s: decode %s: %v", path, member.raw, err)
		}
	}
	return members, results, reads
}
