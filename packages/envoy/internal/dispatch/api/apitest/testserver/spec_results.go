//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
	github := apitest.NewSpecGitHub()
	for _, change := range adjust {
		change(github)
	}
	pemText := apitest.FixtureAppPEM(t)
	serving.App = &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText}
	serving.GithubAPIBase = github.Serve(t)
	rig := NewBrokerTokenRigOn(t, serving)
	for _, project := range []string{apitest.SpecResultsProject, "OTHER"} {
		if created := rig.AsPerson(t, http.MethodPost, "/api/v2/projects", map[string]any{"key": project, "name": project}); created.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, created.Code, created.Body.String())
		}
	}
	if set := rig.AsPerson(t, http.MethodPatch, "/api/v2/projects/"+apitest.SpecResultsProject, map[string]any{"default_repository": apitest.SpecResultsRepository}); set.Code != http.StatusOK {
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

// SpecCheckResultsPath is the address at which a CI job writes a result of project's spec checks and a person reads them.
func SpecCheckResultsPath(project string) string {
	return "/api/v2/projects/" + project + "/spec-check-results"
}

func (r *SpecResultsRig) Post(t *testing.T, project, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return r.Serve(r.Caller.Presenting(t, http.MethodPost, SpecCheckResultsPath(project), token, body))
}

// ReadResponse is the answer that holds every result at commit, or those of check alone when it is given.
func (r *SpecResultsRig) ReadResponse(t *testing.T, commit, check string) *httptest.ResponseRecorder {
	t.Helper()
	path := SpecCheckResultsPath(apitest.SpecResultsProject) + "?limit=200&commit=" + commit
	if check != "" {
		path += "&check=" + check
	}
	return r.wholePage(t, path)
}

func (r *SpecResultsRig) wholePage(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	response := r.AsPerson(t, http.MethodGet, path, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
	}
	members := apitest.DecodeBody[map[string]json.RawMessage](t, response)
	var items []json.RawMessage
	var total int
	if err := errors.Join(json.Unmarshal(members["items"], &items), json.Unmarshal(members["total"], &total)); err != nil || items == nil || total != len(items) {
		t.Fatalf("GET %s: the page holds %d of %d items in %s, want all: %v", path, len(items), total, response.Body.String(), err)
	}
	return response
}

func (r *SpecResultsRig) Read(t *testing.T, commit, check string) []model.SpecCheckResult {
	t.Helper()
	return apitest.DecodeBody[core.PageForTest[model.SpecCheckResult]](t, r.ReadResponse(t, commit, check)).Items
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

// SpecCheckRunReadsPath is the address at which a person reads what Dispatch recorded of project's CI-results runs.
func SpecCheckRunReadsPath(project string) string {
	return "/api/v2/projects/" + project + "/spec-check-run-reads"
}

// ReadRunReads is every read that Dispatch recorded of project's CI-results runs at commit.
func (r *SpecResultsRig) ReadRunReads(t *testing.T, project, commit string) []apitest.WireRunRead {
	t.Helper()
	path := SpecCheckRunReadsPath(project) + "?limit=200&commit=" + commit
	return apitest.DecodeBody[core.PageForTest[apitest.WireRunRead]](t, r.wholePage(t, path)).Items
}
