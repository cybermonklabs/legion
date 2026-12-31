//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apiMoveGithub "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/github"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

type SnippetRig struct {
	Handler  http.Handler
	Database *store.Store
	Deps     core.Deps
	Served   *api.ServerForTest
	Github   *apitest.SnippetGitHub
}

func SnippetRigOn(t *testing.T, options TestServerOptions) *SnippetRig {
	t.Helper()
	github := &apitest.SnippetGitHub{
		Branches: map[string]string{
			apitest.SnippetRepository + "@main":             apitest.SnippetBranchHead,
			apitest.SnippetRepository + "@feature/snippets": apitest.SnippetSlashHead,
			apitest.SnippetRepository + "@v1":               apitest.SnippetTagHead,
			apitest.SnippetRepository + "@v1/fix":           apitest.SnippetSlashHead,
		},
		Files: map[string]string{
			apitest.SnippetRepository + "@" + apitest.SnippetBranchHead + ":main.go": apitest.SnippetLines(30),
			apitest.SnippetRepository + "@" + apitest.SnippetCommit + ":main.go":     apitest.SnippetLines(30),
			apitest.SnippetRepository + "@" + apitest.SnippetSlashHead + ":main.go":  apitest.SnippetLines(30),
			apitest.SnippetRepository + "@" + apitest.SnippetTagHead + ":README.md":  apitest.SnippetLines(3),
		},
		Oversize: map[string]bool{},
		Gone:     map[string]bool{},
	}
	base := githubtest.Server(t, githubtest.Spec{
		Record: func(r *http.Request) {
			request := r.Method + " " + r.URL.Path
			if r.URL.RawQuery != "" {
				request += "?" + r.URL.RawQuery
			}
			github.Mu.Lock()
			github.Requests = append(github.Requests, request)
			github.Mu.Unlock()
		},
		Handle: github.Serve(t).ServeHTTP,
	})
	options.App = &auth.AppConfig{ClientID: "Iv1.snippet", PEM: apitest.FixtureAppPEM(t)}
	options.GithubAPIBase = base
	handler, database, deps, served := NewRegisteredTestServer(t, options)
	return &SnippetRig{Handler: handler, Database: database, Deps: deps, Served: served, Github: github}
}

func (rig *SnippetRig) PrivateProjectNaming(t *testing.T, key, repository string) {
	t.Helper()
	if created := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": key}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: %d %s", key, created.Code, created.Body.String())
	}
	apitest.SeedExec(t, rig.Database, "the project's default repository", `update projects set default_repo = $2 where key = $1`, key, repository)
	ctx := context.Background()
	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the visibility write: %v", err)
	}
	defer tx.Rollback(ctx)
	by := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(ctx, tx, rig.Deps.Events, key, "alice", by); err != nil {
		t.Fatalf("give %s to alice: %v", key, err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, rig.Deps.Events, key, model.ProjectPrivate, by); err != nil {
		t.Fatalf("make %s private: %v", key, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the visibility write: %v", err)
	}
}

func (rig *SnippetRig) Snippet(t *testing.T, login, repository, ref, path string, from, to int) (apiMoveGithub.GitHubSnippetAnswerForTest, string) {
	t.Helper()
	return SnippetAnswer(t, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, apitest.SnippetTarget(repository, ref, path, from, to), nil, login))
}

func SnippetAnswer(t *testing.T, response *httptest.ResponseRecorder) (apiMoveGithub.GitHubSnippetAnswerForTest, string) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("the snippet route answered %d %s, want 200", response.Code, response.Body.String())
	}
	return apitest.DecodeBody[apiMoveGithub.GitHubSnippetAnswerForTest](t, response), response.Body.String()
}
