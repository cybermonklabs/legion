//go:build testhooks

package testserver

import (
	"cmp"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

// RecordResult records a result as the session of the role its body names (implementer where it
// names none), after the proven daemon publishes that session as the role's holder. The body sent
// names no role.
func RecordResult(t *testing.T, daemon apitest.ProvenDaemon, issue string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return RecordResultAsRole(t, daemon, issue, resultRole(body), body)
}

// RecordResultFromHolder records a result as its role's session (implementer where the body names
// none), which must already hold the role. The body sent names no role.
func RecordResultFromHolder(t *testing.T, handler http.Handler, issue string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return recordResultAs(t, handler, issue, resultRole(body), body)
}

// RecordResultAsRole records body on issue as the session ses-<role>, after the proven daemon gives
// that session role. A role outside legionclaim.Roles records as the person alice. The body names no
// role.
func RecordResultAsRole(t *testing.T, daemon apitest.ProvenDaemon, issue, role string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	if slices.Contains(legionclaim.Roles, role) {
		HoldRole(t, daemon, issue, role, "ses-"+role)
	}
	return recordResultAs(t, daemon, issue, role, body)
}

// resultRole takes the role body names out of it, implementer where it names none.
func resultRole(body map[string]any) string {
	role, named := body["role"].(string)
	if !named {
		role = "implementer"
	}
	delete(body, "role")
	return role
}

func recordResultAs(t *testing.T, handler http.Handler, issue, role string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	if !slices.Contains(legionclaim.Roles, role) {
		return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/results", body, "alice")
	}
	body["actor"] = map[string]any{"kind": "session", "id": "ses-" + role}
	return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/results", body)
}

func HoldRole(t *testing.T, daemon apitest.ProvenDaemon, issue, role, session string) {
	t.Helper()
	holders := []issues.IssueRoleHolderForTest{{Role: role, Session: session}}
	for _, stored := range ReadRoleHolders(t, daemon, issue).Holders {
		if stored.Role == role && stored.Session == session {
			return
		}
		if stored.Role != role && stored.Session != session {
			holders = append(holders, issues.IssueRoleHolderForTest{Role: stored.Role, Session: stored.Session})
		}
	}
	response := apitest.DaemonStepRequest(t, daemon, "/api/v2/issues/"+issue+"/role-holder-set", map[string]any{
		"holders": holders, "actor": map[string]any{"kind": "session", "id": core.LegionDaemonSessionOfForTest(issue)},
	})
	if response.Code != http.StatusOK {
		t.Fatalf("give %s the role %s on %s: status=%d body=%s", session, role, issue, response.Code, response.Body.String())
	}
}

func IssueInRepository(t *testing.T, handler http.Handler, project, repo, title string) model.Issue {
	t.Helper()
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": project, "name": title}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
	}
	SetDefaultRepository(t, handler, project, repo)
	return apitest.CreateIssue(t, handler, map[string]any{"project": project, "title": title, "spec": "A spec\n"}, "alice")
}

func ResultsGitHub(t *testing.T, repos map[string]bool, compare func(base, head string) string) (*DaemonStepHandler, *store.Store) {
	t.Helper()
	return ResultsGitHubHolding(t, repos, nil, compare)
}

// drives `GET /repos/{owner}/{repo}/commits/{sha}`, the read refuseUnknownCommit turns on. A
func ResultsGitHubHolding(t *testing.T, repos, held map[string]bool, compare func(base, head string) string) (*DaemonStepHandler, *store.Store) {
	t.Helper()
	return ResultsGitHubWithDefaultBranch(t, repos, held, "main", compare)
}

func ResultsGitHubWithDefaultBranch(
	t *testing.T,
	repos, held map[string]bool,
	defaultBranch string,
	compare func(base, head string) string,
) (*DaemonStepHandler, *store.Store) {
	t.Helper()
	return ResultsGitHubWithDeletedBranch(t, repos, held, defaultBranch, apitest.NoDeletedBranch, compare)
}

func ResultsGitHubWithDeletedBranch(
	t *testing.T,
	repos, held map[string]bool,
	defaultBranch, deletedBranch string,
	compare func(base, head string) string,
) (*DaemonStepHandler, *store.Store) {
	t.Helper()
	return ResultsGitHubAnswering(t, repos, held, defaultBranch, func(base, head string) (int, string) {
		if deletedBranch != apitest.NoDeletedBranch && base == deletedBranch {
			return http.StatusNotFound, ""
		}
		return http.StatusOK, compare(base, head)
	})
}

func ResultsGitHubAnswering(
	t *testing.T,
	repos, held map[string]bool,
	defaultBranch string,
	answer func(base, head string) (int, string),
) (*DaemonStepHandler, *store.Store) {
	t.Helper()
	handler, database, _ := ResultsGitHubServed(t, repos, held, defaultBranch, answer)
	return handler, database
}

func ResultsGitHubServed(
	t *testing.T,
	repos, held map[string]bool,
	defaultBranch string,
	answer func(base, head string) (int, string),
	routes ...apitest.GitHubRoute,
) (*DaemonStepHandler, *store.Store, *api.ServerForTest) {
	t.Helper()
	handler, database, _, served := NewStepTestServer(t, ResultsGitHubOptions(t, repos, held, defaultBranch, answer, routes...))
	return handler, database, served
}

func ResultsGitHubOptions(
	t *testing.T,
	repos, held map[string]bool,
	defaultBranch string,
	answer func(base, head string) (int, string),
	routes ...apitest.GitHubRoute,
) TestServerOptions {
	t.Helper()
	options, _ := ResultsGitHubCountedOptions(t, repos, held, defaultBranch, answer, routes...)
	return options
}

func ResultsGitHubCountedOptions(
	t *testing.T,
	repos, held map[string]bool,
	defaultBranch string,
	answer func(base, head string) (int, string),
	routes ...apitest.GitHubRoute,
) (TestServerOptions, *githubtest.Counter) {
	t.Helper()
	// Read repos on each request, not a copy: a test may drop a repository after the server starts.
	return resultsGitHubOptions(t, func(repo string) (string, bool) {
		return defaultBranch, repos[repo]
	}, nil, held, answer, routes...)
}

// ResultsGitHubBranchesOptions is ResultsGitHubCountedOptions whose GitHub serves each repository
// that branches names with the default branch it names. identity, where it is not nil, gives the full
// name and GitHub id that GitHub answers the repository read of a name with (RepositoryIdentity).
func ResultsGitHubBranchesOptions(
	t *testing.T,
	branches map[string]string,
	identity RepositoryIdentity,
	held map[string]bool,
	answer func(base, head string) (int, string),
	routes ...apitest.GitHubRoute,
) (TestServerOptions, *githubtest.Counter) {
	t.Helper()
	return resultsGitHubOptions(t, func(repo string) (string, bool) {
		branch, served := branches[repo]
		return branch, served
	}, identity, held, answer, routes...)
}

// RepositoryIdentity is the full name and GitHub id that GitHub answers the repository read of name
// with: name and its test id (apitest.TestRepositoryIDOf) for a repository no one renamed, the name
// now and the repository's id for an old name of a renamed repository, and another repository's id
// for a name that repository took.
type RepositoryIdentity func(name string) (fullName string, id int64)

// RenamedRepository is the RepositoryIdentity of a GitHub that renamed old to now: it answers both
// names with now and old's id, and every other name as itself.
func RenamedRepository(old, now string) RepositoryIdentity {
	return func(name string) (string, int64) {
		if strings.EqualFold(name, old) || strings.EqualFold(name, now) {
			return now, apitest.TestRepositoryIDOf(old)
		}
		return name, apitest.TestRepositoryIDOf(name)
	}
}

// resultsGitHubOptions serves a fake GitHub whose repositories, and their default branches, are
// those branchOf answers when each request arrives, each with the full name and id identity gives
// it, or its own name and test id where identity is nil.
func resultsGitHubOptions(
	t *testing.T,
	branchOf func(repo string) (defaultBranch string, served bool),
	identity RepositoryIdentity,
	held map[string]bool,
	answer func(base, head string) (int, string),
	routes ...apitest.GitHubRoute,
) (TestServerOptions, *githubtest.Counter) {
	t.Helper()
	pemText := apitest.FixtureAppPEM(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		if _, served := branchOf(r.PathValue("owner") + "/" + r.PathValue("repo")); !served {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(apitest.PastTheRun).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("owner") + "/" + r.PathValue("repo")
		defaultBranch, served := branchOf(name)
		if !served {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		// GitHub's id of the repository (testPullIDs), so a default-repository write over this
		// fake records it for the project as production does (recordProjectRepository).
		fullName, repositoryID := name, apitest.TestRepositoryIDOf(name)
		if identity != nil {
			fullName, repositoryID = identity(name)
		}
		fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":%q}`, repositoryID, fullName, defaultBranch)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		sha := r.PathValue("sha")
		if held != nil && !held[sha] {
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprintf(w, `{"message":"No commit found for SHA: %s"}`, sha)
			return
		}
		fmt.Fprintf(w, `{"sha":%q}`, sha)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
		base, head, _ := strings.Cut(r.PathValue("basehead"), "...")
		status, comparison := answer(base, head)
		if status != http.StatusOK {
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"message":%q}`, http.StatusText(status))
			return
		}
		fmt.Fprintf(w, `{"status":%q}`, comparison)
	})
	if commitPulls := "GET /repos/{owner}/{repo}/commits/{sha}/pulls"; !slices.ContainsFunc(routes, func(route apitest.GitHubRoute) bool { return route.Pattern == commitPulls }) {
		mux.HandleFunc(commitPulls, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `[]`) })
	}
	for _, route := range routes {
		mux.HandleFunc(route.Pattern, route.Handler)
	}
	upstream := githubtest.NewCounter(t, githubtest.Spec{Handle: mux.ServeHTTP})
	return TestServerOptions{
		App:           &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText},
		GithubAPIBase: upstream.URL(),
	}, upstream
}

func ProbeGitHubOf(t *testing.T, served *api.ServerForTest, repo string) {
	t.Helper()
	owner, name, _ := strings.Cut(repo, "/")
	if _, err := api.ServerDepsForTest(served).GitHub.RepositoryToken(t.Context(), owner, name); err != nil {
		t.Fatalf("the server's GitHub client could not reach its GitHub for a token of %s: %v", repo, err)
	}
}

func LinkedRepositoriesGitHub(t *testing.T, linked *apitest.LinkedGitHub) (*DaemonStepHandler, *store.Store) {
	t.Helper()
	handler, database, _ := LinkedRepositoriesGitHubWith(t, linked, TestServerOptions{})
	return handler, database
}

func LinkedRepositoriesGitHubWith(t *testing.T, linked *apitest.LinkedGitHub, options TestServerOptions) (*DaemonStepHandler, *store.Store, core.Deps) {
	t.Helper()
	pemText := apitest.FixtureAppPEM(t)
	linked.StateReads, linked.ReadThroughs, linked.Compares = map[string]int{}, map[string]int{}, map[string]int{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		repo := r.PathValue("owner") + "/" + r.PathValue("repo")
		if slices.Contains(linked.Uninstalled, repo) {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		id := 77
		if slices.Contains(linked.Unminted, repo) {
			id = 78
		}
		fmt.Fprintf(w, `{"id":%d,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`, id)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") == "78" {
			w.WriteHeader(linked.MintStatus)
			fmt.Fprint(w, linked.MintBody)
			return
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(apitest.PastTheRun).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		repo := r.PathValue("owner") + "/" + r.PathValue("repo")
		if slices.Contains(linked.Hidden, repo) {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, apitest.TestRepositoryIDOf(repo), repo)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/ref/heads/{branch...}", func(w http.ResponseWriter, r *http.Request) {
		repo, branch := r.PathValue("owner")+"/"+r.PathValue("repo"), r.PathValue("branch")
		head := linked.ExactBranches[repo+":"+branch]
		if head == "" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"ref":%q,"object":{"sha":%q}}`, "refs/heads/"+branch, head)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		repo, sha := r.PathValue("owner")+"/"+r.PathValue("repo"), r.PathValue("sha")
		if slices.Contains(linked.Failing, repo) {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"message":"Service Unavailable"}`)
			return
		}
		if slices.Contains(linked.Sealed, repo) {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
			return
		}
		if !slices.Contains(linked.Held[repo], sha) {
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprintf(w, `{"message":"No commit found for SHA: %s"}`, sha)
			return
		}
		fmt.Fprintf(w, `{"sha":%q}`, sha)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		repo, number := r.PathValue("owner")+"/"+r.PathValue("repo"), r.PathValue("number")
		linked.Mu.Lock()
		linked.StateReads[repo]++
		linked.Mu.Unlock()
		switch {
		case slices.Contains(linked.Refusing, repo):
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
			return
		case slices.Contains(linked.RateLimited, repo):
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("Retry-After", strconv.Itoa(int(apitest.RateLimitWait/time.Second)))
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"API rate limit exceeded for installation ID 77."}`)
			return
		case slices.Contains(linked.Erroring, repo):
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprintf(w, `{"message":%q}`, cmp.Or(linked.ErrorMessage, "Server Error"))
			return
		}
		key := repo + "#" + number
		linked.Mu.Lock()
		merge, full := linked.Merged[key]
		linked.Mu.Unlock()
		switch linked.Pulls[key] {
		case "open":
			fmt.Fprintf(w, `{"number":%s,"state":"open","merged":false,"merged_at":null}`, number)
		case "merged":
			if full {
				merge.Serve(w, repo, number)
				return
			}
			fmt.Fprintf(w, `{"number":%s,"state":"closed","merged":true,"merged_at":"2026-11-14T00:00:00Z"}`, number)
		case "closed":
			fmt.Fprintf(w, `{"number":%s,"state":"closed","merged":false,"merged_at":null}`, number)
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		}
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		repo := r.PathValue("owner") + "/" + r.PathValue("repo")
		linked.Mu.Lock()
		linked.ReadThroughs[repo]++
		linked.Mu.Unlock()
		number, heads := linked.Heads[repo+"@"+r.PathValue("sha")]
		if !heads {
			fmt.Fprint(w, `[]`)
			return
		}
		fmt.Fprintf(w, `[{"number":%d,"title":"The second half of the work","body":"","html_url":"https://github.com/%s/pull/%d",
			"state":"open","merged":false,"updated_at":"2026-11-14T00:00:00Z",
			"head":{"ref":"work","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}}}]`,
			number, repo, number, r.PathValue("sha"), repo, repo)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[]`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
		repo := r.PathValue("owner") + "/" + r.PathValue("repo")
		base, head, _ := strings.Cut(r.PathValue("basehead"), "...")
		linked.Mu.Lock()
		linked.Compares[repo]++
		linked.Mu.Unlock()
		switch {
		case !slices.Contains(linked.Held[repo], head):
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		case slices.Contains(linked.Branches[repo+":"+base], head):
			fmt.Fprint(w, `{"status":"behind"}`)
		default:
			fmt.Fprint(w, `{"status":"diverged"}`)
		}
	})
	upstream := githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP, Record: func(r *http.Request) {
		linked.Mu.Lock()
		linked.Served = append(linked.Served, r.Method+" "+r.URL.Path)
		linked.Mu.Unlock()
	}})
	options.App = &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText}
	options.GithubAPIBase = upstream
	handler, database, deps, _ := NewStepTestServer(t, options)
	return handler, database, deps
}

func ReadThroughGitHub(t *testing.T, repos ...string) (*DaemonStepHandler, *store.Store, *api.ServerForTest, *apitest.CommitPullsFake) {
	t.Helper()
	standIn := NewReadThroughStandIn(t, repos...)
	handler, database, served := standIn.Process(t, nil)
	return handler, database, served, standIn.Fake
}

type ReadThroughStandIn struct {
	Pem, Upstream string
	Fake          *apitest.CommitPullsFake
	Records       *apitest.ListenerCIRig
}

func NewReadThroughStandIn(t *testing.T, repos ...string) ReadThroughStandIn {
	t.Helper()
	return NewReadThroughStandInWithChecks(t, nil, repos...)
}

func NewReadThroughStandInWithChecks(t *testing.T, checks http.HandlerFunc, repos ...string) ReadThroughStandIn {
	t.Helper()
	installed := map[string]bool{}
	for _, repo := range repos {
		installed[repo] = true
	}
	fake := &apitest.CommitPullsFake{
		Asked: map[string]int{}, Forks: map[string]bool{}, Names: map[string]string{},
		Gone: map[string]bool{}, CommitReads: map[string]int{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		if !installed[r.PathValue("owner")+"/"+r.PathValue("repo")] {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(apitest.PastTheRun).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", fake.ServeRepository)
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}", fake.ServeCommit)
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", fake.ServeCommitPulls)
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}/commits", fake.ServeCommitList)
	var records *apitest.ListenerCIRig
	if checks != nil {
		mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", checks)
		records = apitest.NewListenerCIRig(t)
	}
	return ReadThroughStandIn{
		Pem:      apitest.FixtureAppPEM(t),
		Upstream: githubtest.Server(t, githubtest.Spec{Record: fake.Record, Handle: mux.ServeHTTP}),
		Fake:     fake,
		Records:  records,
	}
}

func (s ReadThroughStandIn) Process(t *testing.T, database *store.Store) (*DaemonStepHandler, *store.Store, *api.ServerForTest) {
	t.Helper()
	options := TestServerOptions{
		App:           &auth.AppConfig{ClientID: "Iv1.test", PEM: s.Pem},
		GithubAPIBase: s.Upstream,
		Store:         database,
	}
	if s.Records != nil {
		options.StagedCI, options.CiRecords = true, s.Records.Reader
	}
	handler, database, _, served := NewStepTestServer(t, options)
	return handler, database, served
}

func ForgetCommitPullReads(t *testing.T, served *api.ServerForTest) {
	t.Helper()
	(*api.ServerCommitPullsForTest(served)) = delivery.CommitPullReads{}
	if _, err := api.ServerDepsForTest(served).Store.Pool.Exec(t.Context(), `delete from commit_pull_reads`); err != nil {
		t.Fatalf("forget the answered reads every process holds: %v", err)
	}
}

func ResultsGitHubCI(t *testing.T) (*DaemonStepHandler, *store.Store, *apitest.CiRecordRig, *githubtest.Counter) {
	t.Helper()
	return ResultsGitHubCIOf(t, map[string]bool{"acme/widgets": true})
}

func ResultsGitHubCIOf(t *testing.T, repos map[string]bool) (*DaemonStepHandler, *store.Store, *apitest.CiRecordRig, *githubtest.Counter) {
	t.Helper()
	options, github := ResultsGitHubCountedOptions(t, repos, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.CiRecord = apitest.NewCIRecordRig(t)
	handler, database, _, served := NewStepTestServer(t, options)
	ProbeGitHubOf(t, served, "acme/widgets")
	return handler, database, options.CiRecord, github
}
