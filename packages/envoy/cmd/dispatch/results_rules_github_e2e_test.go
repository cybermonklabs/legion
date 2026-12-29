package main

import (
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
)

var rulesInstallationsEvent = map[string]int64{
	rulesRepoEvent:         77,
	"acme/bench":           78,
	"cybermonklabs/legion": 79,
	"acme/infra":           80,
}

type rulesGitHubEvent struct {
	t            *testing.T
	mu           sync.Mutex
	branches     map[string]map[string]string
	files        map[string]*string
	runs         map[string][]map[string]any
	statuses     map[string][]map[string]any
	workflowRuns map[string][]rulesWorkflowRunEvent
	jobLogs      map[string]string
	requests     []string
	counter      *githubtest.Counter
	hold         *rulesHoldEvent
}

func newRulesGitHubEvent(t *testing.T) *rulesGitHubEvent {
	return &rulesGitHubEvent{
		t: t, branches: map[string]map[string]string{}, files: map[string]*string{}, runs: map[string][]map[string]any{},
		statuses: map[string][]map[string]any{}, workflowRuns: map[string][]rulesWorkflowRunEvent{}, jobLogs: map[string]string{},
	}
}

type rulesHoldEvent struct {
	blob             string
	reached, release chan struct{}
	taken            bool
}

func rulesObjectIDEvent(text string) string {
	sum := sha1.Sum([]byte(text))
	return hex.EncodeToString(sum[:])
}

func rulesHeadEvent(repo, head string) string { return repo + "@" + head }

func (g *rulesGitHubEvent) setMain(commit, checksFile string) {
	g.setMainOf(rulesRepoEvent, commit, checksFile)
}

func (g *rulesGitHubEvent) setMainOf(repo, commit, checksFile string) {
	g.setBranchOf(repo, "main", commit, &checksFile)
}

func (g *rulesGitHubEvent) setMainWithNoFile(commit string) {
	g.setBranchOf(rulesRepoEvent, "main", commit, nil)
}

func (g *rulesGitHubEvent) setBranchOf(repo, branch, commit string, checksFile *string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.branches[repo] == nil {
		g.branches[repo] = map[string]string{}
	}
	g.branches[repo][branch] = commit
	g.files[rulesHeadEvent(repo, commit)] = checksFile
}

func (g *rulesGitHubEvent) setRuns(repo, head string, runs ...map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[rulesHeadEvent(repo, head)] = runs
}

func (g *rulesGitHubEvent) setStatuses(repo, head string, statuses ...map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.statuses[rulesHeadEvent(repo, head)] = statuses
}

func (g *rulesGitHubEvent) setWorkflowRuns(repo, head string, runs ...rulesWorkflowRunEvent) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.workflowRuns[rulesHeadEvent(repo, head)] = runs
}

// setJobLog gives job id of repo a log, which the fake serves as GitHub does: a redirect from
// /repos/{owner}/{repo}/actions/jobs/{id}/logs to the log's storage, which is asked with no
// credential. The fake answers 404 for the log of a job given none here, as GitHub does for a job
// whose log it does not hold.
func (g *rulesGitHubEvent) setJobLog(repo string, id int64, log string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.jobLogs[rulesJobLogEvent(repo, strconv.FormatInt(id, 10))] = log
}

func rulesJobLogEvent(repo, id string) string { return repo + "#" + id }

const rulesJobLogStorageEvent = "/job-log-storage/"

func (g *rulesGitHubEvent) holdBlob(checksFile string) *rulesHoldEvent {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hold = &rulesHoldEvent{blob: rulesObjectIDEvent(checksFile), reached: make(chan struct{}), release: make(chan struct{})}
	return g.hold
}

func (g *rulesGitHubEvent) served() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests)
}

var rulesCIReads = []githubtest.Kind{
	githubtest.CheckRuns, githubtest.CheckSuites, githubtest.Statuses, githubtest.WorkflowRuns,
	githubtest.Rollups, githubtest.GraphQLCheckSuites,
}

func (g *rulesGitHubEvent) requireAskedNothingForCI(t *testing.T) {
	t.Helper()
	requests := g.counter.Requests()
	t.Logf("the loopback GitHub took %d requests: %s", len(requests), g.counter.Summary())
	if len(requests) == 0 {
		t.Fatal("the loopback GitHub took no request, so it cannot show that no process read CI there")
	}
	for _, request := range requests {
		if slices.Contains(rulesCIReads, request.Kind) {
			t.Errorf("a process read CI at GitHub (%s): %s %s?%s", request.Kind, request.Method, request.Path, request.Query)
		}
	}
}

func (g *rulesGitHubEvent) record(r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	request := r.Method + " " + r.URL.Path
	if r.URL.RawQuery != "" {
		request += "?" + r.URL.RawQuery
	}
	g.requests = append(g.requests, request)
}

func (g *rulesGitHubEvent) heldRead(r *http.Request) *rulesHoldEvent {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.hold == nil || g.hold.taken || r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/git/blobs/"+g.hold.blob) {
		return nil
	}
	g.hold.taken = true
	return g.hold
}

func rulesCheckRunEvent(id int64, name, conclusion string, appID int64, appSlug string) map[string]any {
	return map[string]any{
		"id": id, "name": name, "status": "completed", "conclusion": conclusion,
		"completed_at": "2026-12-03T10:00:00Z",
		"html_url":     fmt.Sprintf("https://github.com/%s/runs/%d", rulesRepoEvent, id),
		"output":       map[string]any{"title": nil, "summary": nil},
		"app":          map[string]any{"id": appID, "slug": appSlug},
	}
}

func rulesRunningRunEvent(id int64, name string) map[string]any {
	return map[string]any{
		"id": id, "name": name, "status": "in_progress", "conclusion": nil, "completed_at": nil,
		"html_url": fmt.Sprintf("https://github.com/%s/runs/%d", rulesRepoEvent, id),
		"output":   map[string]any{"title": nil, "summary": nil},
		"app":      map[string]any{"id": rulesActionsAppEvent, "slug": rulesActionsAppSlugEvent},
	}
}

func rulesSuiteRunEvent(id int64, name, conclusion string, suite int64, startedAt string) map[string]any {
	run := rulesRunningRunEvent(id, name)
	if conclusion != "" {
		run = rulesCheckRunEvent(id, name, conclusion, rulesActionsAppEvent, rulesActionsAppSlugEvent)
	}
	run["check_suite"] = map[string]any{"id": suite}
	run["started_at"] = nil
	if startedAt != "" {
		run["started_at"] = startedAt
	}
	return run
}

type rulesWorkflowRunEvent struct {
	ID           int64  `json:"id"`
	CheckSuiteID int64  `json:"check_suite_id"`
	Path         string `json:"path"`
	Event        string `json:"event"`
	RunAttempt   int    `json:"run_attempt"`
	RunStartedAt string `json:"run_started_at"`
	Status       string `json:"status"`
	Conclusion   string `json:"conclusion"`
}

func (r rulesWorkflowRunEvent) status() string {
	switch {
	case r.Status != "":
		return r.Status
	case r.Conclusion != "":
		return "completed"
	}
	return "queued"
}

func (r rulesWorkflowRunEvent) listed(repo, head string) map[string]any {
	return map[string]any{
		"id": r.ID, "name": path.Base(r.Path), "check_suite_id": r.CheckSuiteID, "path": r.Path, "event": r.Event,
		"run_attempt": r.RunAttempt, "run_started_at": nullableEvent(r.RunStartedAt), "status": r.status(),
		"conclusion": nullableEvent(r.Conclusion), "head_sha": head,
		"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, r.ID),
	}
}

func nullableEvent(text string) any {
	if text == "" {
		return nil
	}
	return text
}

func rulesRepoPathEvent(path string) (repo, rest string, ok bool) {
	tail, ok := strings.CutPrefix(path, "/repos/")
	if !ok {
		return "", "", false
	}
	parts := strings.SplitN(tail, "/", 3)
	if len(parts) < 2 {
		return "", "", false
	}
	if len(parts) == 3 {
		rest = "/" + parts[2]
	}
	return parts[0] + "/" + parts[1], rest, true
}

func rulesInstallationEvent(id int64, repo string) map[string]any {
	owner, _, _ := strings.Cut(repo, "/")
	return map[string]any{
		"id": id, "app_id": 4242, "app_slug": "results-rules", "account": map[string]any{"login": owner},
		"permissions": map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read"},
	}
}

func (g *rulesGitHubEvent) serve(w http.ResponseWriter, r *http.Request) {
	if hold := g.heldRead(r); hold != nil {
		close(hold.reached)
		select {
		case <-hold.release:
		case <-r.Context().Done():
			return
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	target := r.URL.Path
	switch {
	case r.Method == http.MethodGet && target == "/app/installations":
		_, _ = io.WriteString(w, "[]")
		return
	case r.Method == http.MethodGet && target == "/app":
		_, _ = io.WriteString(w, `{"id":4242,"slug":"results-rules"}`)
		return
	case r.Method == http.MethodPost && target == "/graphql":
		g.serveRollups(w, r)
		return
	case r.Method == http.MethodGet && strings.HasPrefix(target, rulesJobLogStorageEvent):
		g.serveJobLogStorage(w, r, strings.TrimPrefix(target, rulesJobLogStorageEvent))
		return
	}
	if installation, ok := strings.CutPrefix(target, "/app/installations/"); ok {
		g.serveInstallation(w, r, installation)
		return
	}
	repo, rest, ok := rulesRepoPathEvent(target)
	if !ok {
		githubtest.Unexpected(g.t, w, r)
		return
	}
	installation, installed := rulesInstallationsEvent[repo]
	branches := g.branches[repo]
	refBranch, refAsked := strings.CutPrefix(rest, "/git/ref/heads/")
	headBranch, headAsked := strings.CutPrefix(rest, "/commits/")
	switch {
	case r.Method == http.MethodGet && rest == "/installation" && !installed:
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	case !installed || r.Method != http.MethodGet:
		githubtest.Unexpected(g.t, w, r)
	case rest == "/installation":
		_ = json.NewEncoder(w).Encode(rulesInstallationEvent(installation, repo))
	case rest == "":
		_ = json.NewEncoder(w).Encode(map[string]any{"id": installation, "full_name": repo, "default_branch": "main"})
	case strings.HasPrefix(rest, "/commits/") && strings.HasSuffix(rest, "/check-runs"):
		g.serveRuns(w, r, repo, strings.TrimSuffix(strings.TrimPrefix(rest, "/commits/"), "/check-runs"))
	case strings.HasPrefix(rest, "/commits/") && strings.HasSuffix(rest, "/check-suites"):
		g.serveSuites(w, r, repo, strings.TrimSuffix(strings.TrimPrefix(rest, "/commits/"), "/check-suites"))
	case strings.HasPrefix(rest, "/commits/") && strings.HasSuffix(rest, "/status"):
		g.serveCombinedStatus(w, repo, strings.TrimSuffix(strings.TrimPrefix(rest, "/commits/"), "/status"))
	case strings.HasPrefix(rest, "/commits/") && strings.HasSuffix(rest, "/statuses"):
		g.serveStatuses(w, r, repo, strings.TrimSuffix(strings.TrimPrefix(rest, "/commits/"), "/statuses"))
	case rest == "/actions/runs" && r.URL.Query().Get("head_sha") != "":
		g.serveWorkflowRuns(w, r, repo, r.URL.Query().Get("head_sha"))
	case strings.HasPrefix(rest, "/actions/jobs/") && strings.HasSuffix(rest, "/logs"):
		g.serveJobLog(w, repo, strings.TrimSuffix(strings.TrimPrefix(rest, "/actions/jobs/"), "/logs"))
	case len(branches) == 0:
		githubtest.Unexpected(g.t, w, r)
	case refAsked && branches[refBranch] != "":
		_ = json.NewEncoder(w).Encode(map[string]any{"ref": "refs/heads/" + refBranch, "object": map[string]any{"sha": branches[refBranch]}})
	case headAsked && branches[headBranch] != "":
		_, _ = io.WriteString(w, branches[headBranch])
	case strings.HasPrefix(rest, "/git/trees/"):
		g.serveTree(w, r, repo, strings.TrimPrefix(rest, "/git/trees/"))
	case strings.HasPrefix(rest, "/git/blobs/"):
		g.serveBlob(w, r, repo, strings.TrimPrefix(rest, "/git/blobs/"))
	default:
		githubtest.Unexpected(g.t, w, r)
	}
}

// serveJobLog answers GET /repos/{owner}/{repo}/actions/jobs/{id}/logs as GitHub does: 302 to the
// log's storage for a job given a log (setJobLog), and 404 for any other job.
func (g *rulesGitHubEvent) serveJobLog(w http.ResponseWriter, repo, id string) {
	if _, ok := g.jobLogs[rulesJobLogEvent(repo, id)]; !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found","documentation_url":"https://docs.github.com/rest/actions/workflow-jobs#download-job-logs-for-a-workflow-run","status":"404"}`)
		return
	}
	w.Header().Set("Location", rulesJobLogStorageEvent+url.PathEscape(rulesJobLogEvent(repo, id))+"?sig=storage")
	w.WriteHeader(http.StatusFound)
}

// serveJobLogStorage answers a read of the storage serveJobLog names. Storage takes no credential;
// that the reader sends none is asserted where its client is read whole
// (internal/dispatch/joblogrefusals/queue_test.go).
func (g *rulesGitHubEvent) serveJobLogStorage(w http.ResponseWriter, r *http.Request, named string) {
	key, err := url.PathUnescape(named)
	log, ok := g.jobLogs[key]
	if err != nil || !ok {
		githubtest.Unexpected(g.t, w, r)
		return
	}
	w.Header().Set("Content-Type", "text/plain")
	_, _ = io.WriteString(w, log)
}

func (g *rulesGitHubEvent) serveInstallation(w http.ResponseWriter, r *http.Request, named string) {
	number, mint := strings.CutSuffix(named, "/access_tokens")
	for repo, installation := range rulesInstallationsEvent {
		if strconv.FormatInt(installation, 10) != number {
			continue
		}
		switch {
		case mint && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token": "ghs_results_rules_" + number, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			})
		case !mint && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(rulesInstallationEvent(installation, repo))
		default:
			githubtest.Unexpected(g.t, w, r)
		}
		return
	}
	githubtest.Unexpected(g.t, w, r)
}

func rulesPageEvent[T any](w http.ResponseWriter, r *http.Request, items []T) []T {
	query := r.URL.Query()
	perPage, page := 30, 1
	if asked, err := strconv.Atoi(query.Get("per_page")); err == nil && asked > 0 {
		perPage = asked
	}
	if asked, err := strconv.Atoi(query.Get("page")); err == nil && asked > 0 {
		page = asked
	}
	start := min((page-1)*perPage, len(items))
	end := min(start+perPage, len(items))
	if end < len(items) {
		githubtest.LinkNextPage(w, r, page+1)
	}
	return items[start:end]
}

func (g *rulesGitHubEvent) serveRuns(w http.ResponseWriter, r *http.Request, repo, head string) {
	runs := g.runs[rulesHeadEvent(repo, head)]
	listed := []map[string]any{}
	for _, run := range rulesPageEvent(w, r, runs) {
		run = maps.Clone(run)
		run["head_sha"] = head
		listed = append(listed, run)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": listed})
}

func (g *rulesGitHubEvent) serveSuites(w http.ResponseWriter, r *http.Request, repo, head string) {
	var suites []map[string]any
	byID := map[string]map[string]any{}
	for _, run := range g.runs[rulesHeadEvent(repo, head)] {
		listed, ok := run["check_suite"].(map[string]any)
		if !ok {
			continue
		}
		id := fmt.Sprint(listed["id"])
		suite, held := byID[id]
		if !held {
			suite = map[string]any{"id": listed["id"], "head_sha": head, "status": "completed", "conclusion": "success", "app": run["app"]}
			byID[id] = suite
			suites = append(suites, suite)
		}
		switch {
		case run["status"] != "completed":
			suite["status"], suite["conclusion"] = "in_progress", nil
		case suite["status"] == "completed" && rulesFailedEvent(run):
			suite["conclusion"] = "failure"
		}
	}
	listed := append([]map[string]any{}, rulesPageEvent(w, r, suites)...)
	_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(suites), "check_suites": listed})
}

func rulesFailedEvent(run map[string]any) bool {
	switch run["conclusion"] {
	case "success", "neutral", "skipped":
		return false
	}
	return true
}

func (g *rulesGitHubEvent) serveCombinedStatus(w http.ResponseWriter, repo, head string) {
	newest := []map[string]any{}
	seen := map[any]bool{}
	for _, status := range g.statuses[rulesHeadEvent(repo, head)] {
		if !seen[status["context"]] {
			seen[status["context"]] = true
			newest = append(newest, status)
		}
	}
	state := "success"
	if len(newest) == 0 {
		state = "pending"
	}
	for _, status := range newest {
		switch status["state"] {
		case "failure", "error":
			state = "failure"
		case "pending":
			if state != "failure" {
				state = "pending"
			}
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"state": state, "sha": head, "total_count": len(newest), "statuses": newest})
}

func (g *rulesGitHubEvent) serveStatuses(w http.ResponseWriter, r *http.Request, repo, head string) {
	_ = json.NewEncoder(w).Encode(append([]map[string]any{}, rulesPageEvent(w, r, g.statuses[rulesHeadEvent(repo, head)])...))
}

func (g *rulesGitHubEvent) serveRollups(w http.ResponseWriter, r *http.Request) {
	var asked struct {
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
		githubtest.Unexpected(g.t, w, r)
		return
	}
	data := map[string]any{}
	for i := 0; ; i++ {
		index := strconv.Itoa(i)
		owner, ownerNamed := asked.Variables["o"+index].(string)
		name, nameNamed := asked.Variables["n"+index].(string)
		sha, shaNamed := asked.Variables["s"+index].(string)
		if !ownerNamed || !nameNamed || !shaNamed {
			break
		}
		var rollup any
		if runs := g.runs[rulesHeadEvent(owner+"/"+name, sha)]; len(runs) > 0 {
			state := "SUCCESS"
			for _, run := range runs {
				if run["status"] != "completed" {
					state = "PENDING"
					break
				}
				if rulesFailedEvent(run) {
					state = "FAILURE"
				}
			}
			rollup = map[string]any{"state": state}
		}
		data["h"+index] = map[string]any{"object": map[string]any{"statusCheckRollup": rollup}}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func (g *rulesGitHubEvent) serveWorkflowRuns(w http.ResponseWriter, r *http.Request, repo, head string) {
	runs := g.workflowRuns[rulesHeadEvent(repo, head)]
	listed := []map[string]any{}
	for _, run := range rulesPageEvent(w, r, runs) {
		listed = append(listed, run.listed(repo, head))
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "workflow_runs": listed})
}

func (g *rulesGitHubEvent) serveTree(w http.ResponseWriter, r *http.Request, repo, named string) {
	commit, directory, _ := strings.Cut(named, ":")
	checksFile, given := g.files[rulesHeadEvent(repo, commit)]
	switch {
	case given && directory == ".dispatch":
		entries := []map[string]any{{"path": "architecture", "mode": "040000", "type": "tree", "sha": rulesEmptyTreeEvent}}
		if checksFile != nil {
			entries = append(entries, map[string]any{
				"path": "ci-checks.yaml", "mode": "100644", "type": "blob", "sha": rulesObjectIDEvent(*checksFile), "size": len(*checksFile),
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"sha": rulesObjectIDEvent(".dispatch of " + commit), "truncated": false, "tree": entries})
	case given && directory == ".dispatch/architecture":
		_ = json.NewEncoder(w).Encode(map[string]any{"sha": rulesEmptyTreeEvent, "truncated": false, "tree": []any{}})
	default:
		githubtest.Unexpected(g.t, w, r)
	}
}

func (g *rulesGitHubEvent) serveBlob(w http.ResponseWriter, r *http.Request, repo, id string) {
	for commit, checksFile := range g.files {
		if strings.HasPrefix(commit, repo+"@") && checksFile != nil && rulesObjectIDEvent(*checksFile) == id {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sha": id, "size": len(*checksFile), "encoding": "base64",
				"content": base64.StdEncoding.EncodeToString([]byte(*checksFile)),
			})
			return
		}
	}
	githubtest.Unexpected(g.t, w, r)
}

func rulesFixtureEvent[T any](t *testing.T, name string) []T {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "dispatch", "api", "testdata", name))
	if err != nil {
		t.Fatalf("read the fixture %s: %v", name, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var lines []T
	for {
		var line T
		err := decoder.Decode(&line)
		if errors.Is(err, io.EOF) {
			return lines
		}
		if err != nil {
			t.Fatalf("decode line %d of the fixture %s: %v", len(lines)+1, name, err)
		}
		lines = append(lines, line)
	}
}
