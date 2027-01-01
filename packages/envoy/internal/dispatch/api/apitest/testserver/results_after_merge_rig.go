//go:build testhooks

package testserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

type AfterMergeRig struct {
	Handler  http.Handler
	Database *store.Store
	Served   *api.ServerForTest
	Github   *apitest.AfterMergeGitHub
	// linked is done once the rig's first issue has linked its project to the repository. Cases that
	// run at once on one rig wait for it.
	linked sync.Once
}

func NewAfterMergeRig(t *testing.T) *AfterMergeRig {
	t.Helper()
	return NewAfterMergeRigWithSource(t, nil)
}

func NewAfterMergeRigWithSource(t *testing.T, source githubapp.RepositoryTokenSource) *AfterMergeRig {
	t.Helper()
	options, github := AfterMergeGitHubOptions(t, source)
	handler, database, deps, served := NewRegisteredTestServer(t, options)
	if source != nil && deps.GitHub != nil {
		t.Fatal("the results token source enabled the App client")
	}
	return &AfterMergeRig{Handler: handler, Database: database, Github: github, Served: served}
}

func AfterMergeGitHubOptions(t *testing.T, source githubapp.RepositoryTokenSource) (TestServerOptions, *apitest.AfterMergeGitHub) {
	t.Helper()
	options := TestServerOptions{ResultsGitHubTokenSource: source}
	if source == nil {
		options.App = &auth.AppConfig{ClientID: "Iv1.test", PEM: apitest.FixtureAppPEM(t)}
	}
	github := &apitest.AfterMergeGitHub{
		Carries: map[string][]string{}, Holds: map[string][]string{},
		Pulls: map[int]map[string]any{}, PullStatus: map[int]int{},
		Heads: map[string]string{}, Tags: map[string]string{},
		Compares: map[string]int{}, PullReads: map[int]int{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, apitest.TestRepositoryIDOf(r.PathValue("owner")+"/"+r.PathValue("repo")), r.PathValue("owner")+"/"+r.PathValue("repo"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"sha":%q}`, r.PathValue("sha"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[]`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{basehead}", github.Compare)
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/ref/heads/{branch}", github.ExactBranch)
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}", github.Pull)
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[]`)
	})
	upstream := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if source != nil && (r.Header.Get("Authorization") != "Bearer "+apitest.AfterMergeReadToken ||
			r.Method != http.MethodGet || strings.HasSuffix(r.URL.Path, "/installation")) {
			t.Errorf("results-only GitHub fixture received an unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	}})
	options.GithubAPIBase = upstream
	return options, github
}

func (r *AfterMergeRig) Issue(t *testing.T, title, verification string) string {
	t.Helper()
	var key string
	r.linked.Do(func() { key = IssueInRepository(t, r.Handler, apitest.AfterMergeProject, "acme/widgets", title).Key })
	if key != "" {
		apitest.UploadDocument(t, r.Handler, "/api/v1/issues/"+key, "verification.md", verification)
		return key
	}
	return apitest.IssueOfProject(t, r.Handler, apitest.AfterMergeProject, title, verification)
}

func (r *AfterMergeRig) Record(t *testing.T, issue, check, role, verdict, commit string) string {
	t.Helper()
	return RecordAfterMerge(t, r.Handler, issue, check, role, verdict, commit)
}

func (r *AfterMergeRig) Read(t *testing.T, issue string) map[string]apitest.AfterMergeCheck {
	t.Helper()
	return apitest.ReadAfterMerge(t, r.Handler, issue)
}

func RecordAfterMerge(t *testing.T, handler http.Handler, issue, check, role, verdict, commit string) string {
	t.Helper()
	fields := map[string]any{"role": role}
	if verdict == "fail" {
		fields["failed"] = 1
	}
	response := RecordResult(t, handler, issue, apitest.ResultBody(check, verdict, commit, fields))
	if response.Code != http.StatusCreated {
		t.Fatalf("record %s's %s of %s at %s: status=%d body=%s", role, verdict, check, commit, response.Code, response.Body.String())
	}
	var recorded struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &recorded); err != nil || recorded.Result.ID == "" {
		t.Fatalf("decode the recorded %s: %v (body %s)", verdict, err, response.Body.String())
	}
	return recorded.Result.ID
}
