// results_after_merge_rig_test.go builds the Dispatch the tests of a check compared with a branch
// drive (results_branch_newest_test.go, results_after_merge_test.go): issues of one repository,
// acme/widgets, whose default branch is main, and a GitHub stand-in that answers each compare read
// from the test's own table and each pull request read with the whole pull request. A test writes
// a merged pull request's row with writeHeadOnBase, which stores no merge commit, and the stand-in
// gives the read that refreshes it the merge commit and its time. The rig reads the route's answer
// as JSON into the types of this file and is made of helpers older than the merge rule, so a test
// on it builds at a commit before that rule and fails there on its own assertion.
package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const afterMergeProject = "ACME"

type afterMergeGitHub struct {
	mu                sync.Mutex
	carries           map[string][]string
	holds             map[string][]string
	heads             map[string]string
	tags              map[string]string
	failing           []string
	pulls             map[int]map[string]any
	pullStatus        map[int]int
	compares          map[string]int
	pullReads         map[int]int
	beforeExactBranch func()
}

func (g *afterMergeGitHub) carry(branch string, commits ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.carries[branch] = append(g.carries[branch], commits...)
}

func (g *afterMergeGitHub) shadowBranchWithTag(name, branchHead, tagHead string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.heads[name], g.tags[name] = branchHead, tagHead
}

func (g *afterMergeGitHub) exactBranch(w http.ResponseWriter, r *http.Request) {
	branch := r.PathValue("branch")
	g.mu.Lock()
	head := g.branchHead(branch)
	before := g.beforeExactBranch
	g.mu.Unlock()
	if before != nil {
		before()
	}
	if head == "" {
		http.NotFound(w, r)
		return
	}
	fmt.Fprintf(w, `{"ref":%q,"object":{"sha":%q}}`, "refs/heads/"+branch, head)
}

// branchHead is called with the fixture lock held.
func (g *afterMergeGitHub) branchHead(branch string) string {
	if head := g.heads[branch]; head != "" {
		return head
	}
	if commits := g.carries[branch]; len(commits) > 0 {
		return commits[len(commits)-1]
	}
	return ""
}

func (g *afterMergeGitHub) hold(merge string, commits ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, commit := range commits {
		g.holds[commit] = append(g.holds[commit], merge)
	}
}

func (g *afterMergeGitHub) fail(commit string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.failing = append(g.failing, commit)
}

func (g *afterMergeGitHub) setPull(number int, pull map[string]any, status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[number] = pull
	if status != 0 {
		g.pullStatus[number] = status
	}
}

func (g *afterMergeGitHub) comparesOf(base, head string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.compares[base+"..."+head]
}

func (g *afterMergeGitHub) pullReadsOf(number int) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.pullReads[number]
}

func (g *afterMergeGitHub) compare(w http.ResponseWriter, r *http.Request) {
	base, head, _ := strings.Cut(r.PathValue("basehead"), "...")
	g.mu.Lock()
	g.compares[base+"..."+head]++
	if tag := g.tags[base]; tag != "" {
		base = tag
	}
	failing := slices.Contains(g.failing, base) || slices.Contains(g.failing, head)
	carried, branch := g.carries[base]
	behind := slices.Contains(carried, head)
	if !branch {
		behind = slices.Contains(g.holds[base], head)
		for branch := range g.carries {
			if base == g.branchHead(branch) {
				behind = behind || slices.Contains(g.carries[branch], head)
			}
		}
	}
	g.mu.Unlock()
	switch {
	case failing:
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, `{"message":"Bad Gateway"}`)
	case behind:
		fmt.Fprint(w, `{"status":"behind"}`)
	default:
		fmt.Fprint(w, `{"status":"diverged"}`)
	}
}

func (g *afterMergeGitHub) pull(w http.ResponseWriter, r *http.Request) {
	number, err := strconv.Atoi(r.PathValue("number"))
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	g.mu.Lock()
	g.pullReads[number]++
	pull, held := g.pulls[number]
	status := g.pullStatus[number]
	g.mu.Unlock()
	switch {
	case status != 0:
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"message":%q}`, http.StatusText(status))
		return
	case !held:
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
		return
	}
	answer := map[string]any{"updated_at": time.Now().UTC().Format(time.RFC3339Nano)}
	for name, value := range pull {
		answer[name] = value
	}
	body, err := json.Marshal(answer)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(body)
}

func afterMergePull(issue string, number int, head, headRef, base, merge, mergedAt string) map[string]any {
	var mergeCommit any
	if merge != "" {
		mergeCommit = merge
	}
	return map[string]any{
		"number": number, "title": issue + ": the work", "body": "",
		"html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
		"user":     map[string]any{"login": "alice"}, "labels": []any{},
		"state": "closed", "merged": true, "merged_at": mergedAt, "merge_commit_sha": mergeCommit,
		"created_at": "2026-11-20T09:00:00Z",
		"head":       map[string]any{"ref": headRef, "sha": head, "repo": map[string]any{"full_name": "acme/widgets"}},
		"base":       map[string]any{"ref": base},
	}
}

type afterMergeRig struct {
	handler  http.Handler
	database *store.Store
	served   *server
	github   *afterMergeGitHub
	served   *server
	issues   int
}

func newAfterMergeRig(t *testing.T) *afterMergeRig {
	t.Helper()
	return newAfterMergeRigWithSource(t, nil)
}

const afterMergeReadToken = "test-after-merge-installation"

func newAfterMergeRigWithSource(t *testing.T, source githubapp.RepositoryTokenSource) *afterMergeRig {
	t.Helper()
	options, github := afterMergeGitHubOptions(t, source)
	handler, database, deps, served := newRegisteredTestServer(t, options)
	if source != nil && deps.GitHub != nil {
		t.Fatal("the results token source enabled the App client")
	}
	return &afterMergeRig{handler: handler, database: database, github: github, served: served}
}

func afterMergeGitHubOptions(t *testing.T, source githubapp.RepositoryTokenSource) (testServerOptions, *afterMergeGitHub) {
	t.Helper()
	options := testServerOptions{resultsGitHubTokenSource: source}
	if source == nil {
		options.app = &auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)}
	}
	github := &afterMergeGitHub{
		carries: map[string][]string{}, holds: map[string][]string{},
		pulls: map[int]map[string]any{}, pullStatus: map[int]int{},
		heads: map[string]string{}, tags: map[string]string{},
		compares: map[string]int{}, pullReads: map[int]int{},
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
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, r.PathValue("owner")+"/"+r.PathValue("repo"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"sha":%q}`, r.PathValue("sha"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[]`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{basehead}", github.compare)
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/ref/heads/{branch}", github.exactBranch)
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}", github.pull)
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[]`)
	})
	upstream := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if source != nil && (r.Header.Get("Authorization") != "Bearer "+afterMergeReadToken ||
			r.Method != http.MethodGet || strings.HasSuffix(r.URL.Path, "/installation")) {
			t.Errorf("results-only GitHub fixture received an unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	}})
	options.githubAPIBase = upstream
<<<<<<< HEAD
	return options, github
||||||| merged common ancestors
	handler, database, deps, _ := newRegisteredTestServer(t, options)
	if source != nil && deps.GitHub != nil {
		t.Fatal("the results token source enabled the App client")
	}
	return &afterMergeRig{handler: handler, database: database, github: github}
=======
	handler, database, deps, served := newRegisteredTestServer(t, options)
	if source != nil && deps.GitHub != nil {
		t.Fatal("the results token source enabled the App client")
	}
	return &afterMergeRig{handler: handler, database: database, github: github, served: served}
>>>>>>> d4c493a1
}

func (r *afterMergeRig) issue(t *testing.T, title, verification string) string {
	t.Helper()
	r.issues++
	if r.issues == 1 {
		key := issueInRepository(t, r.handler, afterMergeProject, "acme/widgets", title).Key
		uploadDocument(t, r.handler, "/api/v1/issues/"+key, "verification.md", verification)
		return key
	}
	return issueOfProject(t, r.handler, afterMergeProject, title, verification)
}

func (r *afterMergeRig) record(t *testing.T, issue, check, role, verdict, commit string) string {
	t.Helper()
	return recordAfterMerge(t, r.handler, issue, check, role, verdict, commit)
}

func (r *afterMergeRig) read(t *testing.T, issue string) map[string]afterMergeCheck {
	t.Helper()
	return readAfterMerge(t, r.handler, issue)
}

func recordAfterMerge(t *testing.T, handler http.Handler, issue, check, role, verdict, commit string) string {
	t.Helper()
	fields := map[string]any{"role": role}
	if verdict == "fail" {
		fields["failed"] = 1
	}
	response := recordResult(t, handler, issue, resultBody(check, verdict, commit, fields))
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

type afterMergeStands struct {
	Answer  string   `json:"answer"`
	Reason  string   `json:"reason"`
	Roles   []string `json:"roles"`
	Results []string `json:"results"`
	Commit  string   `json:"commit"`
}

type afterMergeBasis struct {
	Kind        string `json:"kind"`
	Repo        string `json:"repo"`
	Branch      string `json:"branch"`
	MergeCommit string `json:"merge_commit"`
}

type afterMergeResult struct {
	ID           string `json:"id"`
	CommitStands *struct {
		Answer string           `json:"answer"`
		Reason string           `json:"reason"`
		Repo   string           `json:"repo"`
		Basis  *afterMergeBasis `json:"basis"`
	} `json:"commit_stands"`
}

type afterMergeCheck struct {
	ComparedWith    []afterMergeBasis  `json:"compared_with"`
	ComparedNothing string             `json:"compared_nothing"`
	PassStands      afterMergeStands   `json:"pass_stands"`
	Results         []afterMergeResult `json:"results"`
}

func (c afterMergeCheck) result(t *testing.T, id string) afterMergeResult {
	t.Helper()
	for _, result := range c.Results {
		if result.ID == id {
			if result.CommitStands == nil {
				t.Fatalf("the result %s carries no commit_stands", id)
			}
			return result
		}
	}
	t.Fatalf("the check holds no result %s: %+v", id, c.Results)
	return afterMergeResult{}
}

func readAfterMerge(t *testing.T, handler http.Handler, issue string) map[string]afterMergeCheck {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	var read struct {
		Checks []struct {
			BlockID string `json:"block_id"`
			afterMergeCheck
		} `json:"checks"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the results of %s: %v", issue, err)
	}
	checks := map[string]afterMergeCheck{}
	for _, check := range read.Checks {
		checks[check.BlockID] = check.afterMergeCheck
	}
	return checks
}
