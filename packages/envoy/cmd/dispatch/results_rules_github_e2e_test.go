//go:build e2e

package main

// The loopback GitHub of the result-rule tests (results_rules_*_e2e_test.go), which the GitHub App
// of each test's envoy-dispatch calls (rulesGitHub, startRulesServerOn): the App's installation on
// each repository it serves, the branches, .dispatch files and commits a test gives it, and the
// check runs and workflow runs a CI reconcile pass may read; and rulesFixture, the check runs and
// workflow runs GitHub gave the captured heads of the results read's testdata.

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

// rulesInstallations is the installation of the App on each repository the loopback GitHub
// serves; every other repository, rulesOwnRepo among them, has none.
var rulesInstallations = map[string]int64{
	rulesRepo:              77,
	"acme/bench":           78,
	"cybermonklabs/legion": 79,
	"acme/infra":           80,
}

// rulesGitHub is the loopback GitHub of these tests. For each repository of rulesInstallations it
// answers the installation, its grant and its token, the repository, whose default branch is main,
// and, once the test points a branch at a commit (setBranchOf), that branch and, at each commit the
// test gave, the listing of .dispatch, the listing of .dispatch/architecture and the blob of
// .dispatch/ci-checks.yaml. It answers the installation lookup of any other repository 404, as
// GitHub answers a repository the App is not installed on: the results read of an issue that
// resolves there asks it for that repository's default branch. It also answers the rate reading's
// start with the App's own token: the list of the App's installations, which it answers empty, and
// the App's identity. For the CI reconcile, whose pass a test may let run (reconcileOnce), it
// answers the check runs and check suites of each head the test gives it (setRuns), its commit
// statuses (setStatuses) and its workflow runs (/actions/runs?head_sha=), page by page as GitHub
// links them, and the GraphQL query of the CI rollups a CI reconcile process's first pass sends
// (serveRollups). The results read and the check states settler ask it for none of those: they
// read Dispatch's CI record, which the listener's CI copies feed through the server's CI intake,
// and a test that gives a head runs or statuses here gives the results read nothing. Any other
// request fails the test (githubtest.Unexpected). It records every request it is sent (served),
// and counts each CI read by kind (counter, requireAskedNothingForCI).
type rulesGitHub struct {
	t  *testing.T
	mu sync.Mutex
	// branches is the commit each branch of a repository points at, by repository and then branch.
	branches map[string]map[string]string
	// files is the text of .dispatch/ci-checks.yaml at each commit the test gave, by rulesHead,
	// nil for a commit whose .dispatch holds no such file.
	files map[string]*string
	// runs is the check runs GitHub lists at each head, by rulesHead, in the order given.
	runs map[string][]map[string]any
	// statuses is the commit statuses GitHub lists at each head, by rulesHead, in the order given.
	statuses map[string][]map[string]any
	// workflowRuns is the workflow runs GitHub lists at each head, by rulesHead, in the order
	// given.
	workflowRuns map[string][]rulesWorkflowRun
	// requests is each request the fake was sent, in order (record).
	requests []string
	// counter is the fake's server, which keeps each request with the kind of CI read it is
	// (githubtest.NewCounter); startRulesServerOn starts it.
	counter *githubtest.Counter
	// hold is the blob read the fake holds until the test releases it, nil for none.
	hold *rulesHold
}

// newRulesGitHub is a loopback GitHub that serves nothing yet but the App and its installations.
func newRulesGitHub(t *testing.T) *rulesGitHub {
	return &rulesGitHub{
		t: t, branches: map[string]map[string]string{}, files: map[string]*string{}, runs: map[string][]map[string]any{},
		statuses: map[string][]map[string]any{}, workflowRuns: map[string][]rulesWorkflowRun{},
	}
}

// rulesHold is a read of one blob the loopback GitHub answers only once the test closes release:
// it closes reached as the first read of that blob arrives.
type rulesHold struct {
	blob             string
	reached, release chan struct{}
	taken            bool
}

// rulesObjectID is a git-shaped object id for text: its SHA-1, in hex.
func rulesObjectID(text string) string {
	sum := sha1.Sum([]byte(text))
	return hex.EncodeToString(sum[:])
}

// rulesHead keys a head or a commit of repo.
func rulesHead(repo, head string) string { return repo + "@" + head }

// setMain is setMainOf rulesRepo.
func (g *rulesGitHub) setMain(commit, checksFile string) { g.setMainOf(rulesRepo, commit, checksFile) }

// setMainOf is setBranchOf repo's main.
func (g *rulesGitHub) setMainOf(repo, commit, checksFile string) {
	g.setBranchOf(repo, "main", commit, &checksFile)
}

// setMainWithNoFile points rulesRepo's main at commit, whose .dispatch holds no ci-checks.yaml.
func (g *rulesGitHub) setMainWithNoFile(commit string) { g.setBranchOf(rulesRepo, "main", commit, nil) }

// setBranchOf points repo's branch at commit, whose .dispatch/ci-checks.yaml is checksFile, or
// holds none where checksFile is nil.
func (g *rulesGitHub) setBranchOf(repo, branch, commit string, checksFile *string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.branches[repo] == nil {
		g.branches[repo] = map[string]string{}
	}
	g.branches[repo][branch] = commit
	g.files[rulesHead(repo, commit)] = checksFile
}

// setRuns is the check runs GitHub lists at head in repo, in the order given.
func (g *rulesGitHub) setRuns(repo, head string, runs ...map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[rulesHead(repo, head)] = runs
}

// setStatuses is the commit statuses GitHub lists at head in repo
// (/repos/{owner}/{repo}/commits/{ref}/statuses), in the order given, newest first: each as GitHub
// lists a status, with its id, state, context and created_at.
func (g *rulesGitHub) setStatuses(repo, head string, statuses ...map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.statuses[rulesHead(repo, head)] = statuses
}

// setWorkflowRuns is the workflow runs GitHub lists at head in repo
// (/repos/{owner}/{repo}/actions/runs?head_sha=<head>), in the order given: each run's newest
// attempt, as GitHub lists a run.
func (g *rulesGitHub) setWorkflowRuns(repo, head string, runs ...rulesWorkflowRun) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.workflowRuns[rulesHead(repo, head)] = runs
}

// holdBlob holds the first read of the blob of checksFile from now on (rulesHold).
func (g *rulesGitHub) holdBlob(checksFile string) *rulesHold {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hold = &rulesHold{blob: rulesObjectID(checksFile), reached: make(chan struct{}), release: make(chan struct{})}
	return g.hold
}

// served is each request the fake was sent, in order, as its method, its path and, where it has
// one, its query: `GET /repos/acme/widgets/actions/runs?head_sha=...`.
func (g *rulesGitHub) served() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests)
}

// rulesCIReads are the kinds of CI read at GitHub (githubtest.Kind) that neither the results read
// nor the check states settler makes, since both read Dispatch's CI record alone: a commit's check
// runs, check suites, statuses and workflow runs, and GraphQL's rollups, check suites and status
// contexts.
var rulesCIReads = []githubtest.Kind{
	githubtest.CheckRuns, githubtest.CheckSuites, githubtest.Statuses, githubtest.WorkflowRuns,
	githubtest.Rollups, githubtest.GraphQLCheckSuites,
}

// requireAskedNothingForCI fails the test naming each CI read (rulesCIReads) the loopback GitHub
// took from any process of the test. It fails as well where the fake took no request at all: a fake
// that saw nothing can say nothing of what the processes sent, so its count of CI reads would be a
// zero that proves nothing (githubtest.Counter.Summary answers UNKNOWN for it). Each test that
// calls it imports the architecture first, whose reads of the repository a fake that sees the
// processes' requests takes.
func (g *rulesGitHub) requireAskedNothingForCI(t *testing.T) {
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

// record is the fake's githubtest.Spec.Record.
func (g *rulesGitHub) record(r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	request := r.Method + " " + r.URL.Path
	if r.URL.RawQuery != "" {
		request += "?" + r.URL.RawQuery
	}
	g.requests = append(g.requests, request)
}

// heldRead is the hold r is the first read of, nil where it is none.
func (g *rulesGitHub) heldRead(r *http.Request) *rulesHold {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.hold == nil || g.hold.taken || r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/git/blobs/"+g.hold.blob) {
		return nil
	}
	g.hold.taken = true
	return g.hold
}

// rulesCheckRun is a check run as GitHub lists it at a head: concluded, with its URL, and the App
// that created it, by its id and its slug.
func rulesCheckRun(id int64, name, conclusion string, appID int64, appSlug string) map[string]any {
	return map[string]any{
		"id": id, "name": name, "status": "completed", "conclusion": conclusion,
		"completed_at": "2026-12-03T10:00:00Z",
		"html_url":     fmt.Sprintf("https://github.com/%s/runs/%d", rulesRepo, id),
		"output":       map[string]any{"title": nil, "summary": nil},
		"app":          map[string]any{"id": appID, "slug": appSlug},
	}
}

// rulesRunningRun is a check run GitHub Actions has started and not concluded.
func rulesRunningRun(id int64, name string) map[string]any {
	return map[string]any{
		"id": id, "name": name, "status": "in_progress", "conclusion": nil, "completed_at": nil,
		"html_url": fmt.Sprintf("https://github.com/%s/runs/%d", rulesRepo, id),
		"output":   map[string]any{"title": nil, "summary": nil},
		"app":      map[string]any{"id": rulesActionsApp, "slug": rulesActionsAppSlug},
	}
}

// rulesSuiteRun is a check run of GitHub Actions in check suite suite, started at startedAt (RFC
// 3339, or "" for a run GitHub gives no start): concluded where conclusion is not empty, else in
// progress.
func rulesSuiteRun(id int64, name, conclusion string, suite int64, startedAt string) map[string]any {
	run := rulesRunningRun(id, name)
	if conclusion != "" {
		run = rulesCheckRun(id, name, conclusion, rulesActionsApp, rulesActionsAppSlug)
	}
	run["check_suite"] = map[string]any{"id": suite}
	run["started_at"] = nil
	if startedAt != "" {
		run["started_at"] = startedAt
	}
	return run
}

// rulesWorkflowRun is one attempt of a workflow run at a head, in the fields that GitHub's listing
// of a head's workflow runs and its workflow_run webhook share; a line of a fixture of workflow
// runs (rulesFixture's files) decodes into it. RunStartedAt is RFC 3339, or "" where GitHub gives
// no start. Status is GitHub's (queued, in_progress, completed), and "" reads completed where
// Conclusion is set and queued where it is not.
type rulesWorkflowRun struct {
	ID           int64  `json:"id"`
	CheckSuiteID int64  `json:"check_suite_id"`
	Path         string `json:"path"`
	Event        string `json:"event"`
	RunAttempt   int    `json:"run_attempt"`
	RunStartedAt string `json:"run_started_at"`
	Status       string `json:"status"`
	Conclusion   string `json:"conclusion"`
}

// status is the run's status as GitHub writes it.
func (r rulesWorkflowRun) status() string {
	switch {
	case r.Status != "":
		return r.Status
	case r.Conclusion != "":
		return "completed"
	}
	return "queued"
}

// listed is the run as GitHub lists it among the workflow runs of head in repo.
func (r rulesWorkflowRun) listed(repo, head string) map[string]any {
	return map[string]any{
		"id": r.ID, "name": path.Base(r.Path), "check_suite_id": r.CheckSuiteID, "path": r.Path, "event": r.Event,
		"run_attempt": r.RunAttempt, "run_started_at": nullable(r.RunStartedAt), "status": r.status(),
		"conclusion": nullable(r.Conclusion), "head_sha": head,
		"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, r.ID),
	}
}

// nullable is text as GitHub writes a field it may leave null: null where text is empty.
func nullable(text string) any {
	if text == "" {
		return nil
	}
	return text
}

// rulesRepoPath splits a path under /repos/{owner}/{name} into the repository and the rest of the
// path, which begins with a slash or is empty.
func rulesRepoPath(path string) (repo, rest string, ok bool) {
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

// rulesInstallation is installation id as GitHub answers it: of the App, on the account that owns
// repo, with the permissions the results read and the import need.
func rulesInstallation(id int64, repo string) map[string]any {
	owner, _, _ := strings.Cut(repo, "/")
	return map[string]any{
		"id": id, "app_id": 4242, "app_slug": "results-rules", "account": map[string]any{"login": owner},
		"permissions": map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read"},
	}
}

func (g *rulesGitHub) serve(w http.ResponseWriter, r *http.Request) {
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
	}
	if installation, ok := strings.CutPrefix(target, "/app/installations/"); ok {
		g.serveInstallation(w, r, installation)
		return
	}
	repo, rest, ok := rulesRepoPath(target)
	if !ok {
		githubtest.Unexpected(g.t, w, r)
		return
	}
	installation, installed := rulesInstallations[repo]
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
		_ = json.NewEncoder(w).Encode(rulesInstallation(installation, repo))
	case rest == "":
		_ = json.NewEncoder(w).Encode(map[string]any{"full_name": repo, "default_branch": "main"})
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
	case len(branches) == 0:
		githubtest.Unexpected(g.t, w, r)
	case refAsked && branches[refBranch] != "":
		_ = json.NewEncoder(w).Encode(map[string]any{"ref": "refs/heads/" + refBranch, "object": map[string]any{"sha": branches[refBranch]}})
	case headAsked && branches[headBranch] != "":
		// Ref asks for the commit alone (Accept: application/vnd.github.sha), which GitHub
		// answers as the bare SHA.
		_, _ = io.WriteString(w, branches[headBranch])
	case strings.HasPrefix(rest, "/git/trees/"):
		g.serveTree(w, r, repo, strings.TrimPrefix(rest, "/git/trees/"))
	case strings.HasPrefix(rest, "/git/blobs/"):
		g.serveBlob(w, r, repo, strings.TrimPrefix(rest, "/git/blobs/"))
	default:
		githubtest.Unexpected(g.t, w, r)
	}
}

// serveInstallation answers GET /app/installations/{id} and the mint of its token, POST
// /app/installations/{id}/access_tokens, for an installation of rulesInstallations.
func (g *rulesGitHub) serveInstallation(w http.ResponseWriter, r *http.Request, named string) {
	number, mint := strings.CutSuffix(named, "/access_tokens")
	for repo, installation := range rulesInstallations {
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
			_ = json.NewEncoder(w).Encode(rulesInstallation(installation, repo))
		default:
			githubtest.Unexpected(g.t, w, r)
		}
		return
	}
	githubtest.Unexpected(g.t, w, r)
}

// rulesPage is the page of items a listing request names, of per_page items (GitHub's default of
// 30 where it names none), with the link to the next page set on w where there is one.
func rulesPage[T any](w http.ResponseWriter, r *http.Request, items []T) []T {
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

// serveRuns answers the check runs of head in repo (rulesPage), each with its head_sha as GitHub
// gives it.
func (g *rulesGitHub) serveRuns(w http.ResponseWriter, r *http.Request, repo, head string) {
	runs := g.runs[rulesHead(repo, head)]
	listed := []map[string]any{}
	for _, run := range rulesPage(w, r, runs) {
		run = maps.Clone(run)
		run["head_sha"] = head
		listed = append(listed, run)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": listed})
}

// serveSuites answers the check suites of head in repo: one for each check suite of the runs
// setRuns gave it, in the order of their first runs, by the App of its runs, in progress while one
// of them is, else completed, failure where one of them failed (rulesFailed) and success where none
// did.
func (g *rulesGitHub) serveSuites(w http.ResponseWriter, r *http.Request, repo, head string) {
	var suites []map[string]any
	byID := map[string]map[string]any{}
	for _, run := range g.runs[rulesHead(repo, head)] {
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
		case suite["status"] == "completed" && rulesFailed(run):
			suite["conclusion"] = "failure"
		}
	}
	listed := append([]map[string]any{}, rulesPage(w, r, suites)...)
	_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(suites), "check_suites": listed})
}

// rulesFailed says whether run, a completed check run, concluded other than success, neutral or
// skipped.
func rulesFailed(run map[string]any) bool {
	switch run["conclusion"] {
	case "success", "neutral", "skipped":
		return false
	}
	return true
}

// serveCombinedStatus answers the combined status of head in repo, as GitHub's
// /commits/{ref}/status does: the newest status of each context setStatuses gave it, and the
// combined state, failure where one of them is failure or error, else pending where one is pending
// or there is none, else success.
func (g *rulesGitHub) serveCombinedStatus(w http.ResponseWriter, repo, head string) {
	newest := []map[string]any{}
	seen := map[any]bool{}
	for _, status := range g.statuses[rulesHead(repo, head)] {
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

// serveStatuses answers the commit statuses of head in repo (rulesPage), as GitHub's
// /commits/{ref}/statuses lists them.
func (g *rulesGitHub) serveStatuses(w http.ResponseWriter, r *http.Request, repo, head string) {
	_ = json.NewEncoder(w).Encode(append([]map[string]any{}, rulesPage(w, r, g.statuses[rulesHead(repo, head)])...))
}

// serveRollups answers GitHub's GraphQL query of commits' CI rollups: field h<i> names its
// repository's owner, its name and its commit in the variables o<i>, n<i> and s<i>, from h0 on, and
// answers the commit's statusCheckRollup from the runs setRuns gave it: null where it has none,
// PENDING where one has not completed, else FAILURE where one failed (rulesFailed), else SUCCESS.
// Check suites and commit statuses are no part of it.
func (g *rulesGitHub) serveRollups(w http.ResponseWriter, r *http.Request) {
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
		if runs := g.runs[rulesHead(owner+"/"+name, sha)]; len(runs) > 0 {
			state := "SUCCESS"
			for _, run := range runs {
				if run["status"] != "completed" {
					state = "PENDING"
					break
				}
				if rulesFailed(run) {
					state = "FAILURE"
				}
			}
			rollup = map[string]any{"state": state}
		}
		data["h"+index] = map[string]any{"object": map[string]any{"statusCheckRollup": rollup}}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

// serveWorkflowRuns answers the workflow runs of head in repo (rulesPage).
func (g *rulesGitHub) serveWorkflowRuns(w http.ResponseWriter, r *http.Request, repo, head string) {
	runs := g.workflowRuns[rulesHead(repo, head)]
	listed := []map[string]any{}
	for _, run := range rulesPage(w, r, runs) {
		listed = append(listed, run.listed(repo, head))
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "workflow_runs": listed})
}

// serveTree answers the listing of one directory of repo at a commit, named as
// `<commit>:<directory>`: .dispatch holds the directory architecture and, where the commit holds
// one, the file ci-checks.yaml, and .dispatch/architecture holds nothing. A commit the test gave
// nothing for is a request it did not plan for.
func (g *rulesGitHub) serveTree(w http.ResponseWriter, r *http.Request, repo, named string) {
	commit, directory, _ := strings.Cut(named, ":")
	checksFile, given := g.files[rulesHead(repo, commit)]
	switch {
	case given && directory == ".dispatch":
		entries := []map[string]any{{"path": "architecture", "mode": "040000", "type": "tree", "sha": rulesEmptyTree}}
		if checksFile != nil {
			entries = append(entries, map[string]any{
				"path": "ci-checks.yaml", "mode": "100644", "type": "blob", "sha": rulesObjectID(*checksFile), "size": len(*checksFile),
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"sha": rulesObjectID(".dispatch of " + commit), "truncated": false, "tree": entries})
	case given && directory == ".dispatch/architecture":
		_ = json.NewEncoder(w).Encode(map[string]any{"sha": rulesEmptyTree, "truncated": false, "tree": []any{}})
	default:
		githubtest.Unexpected(g.t, w, r)
	}
}

// serveBlob answers the blob of a .dispatch/ci-checks.yaml the test gave repo, base64 as GitHub
// answers one.
func (g *rulesGitHub) serveBlob(w http.ResponseWriter, r *http.Request, repo, id string) {
	for commit, checksFile := range g.files {
		if strings.HasPrefix(commit, repo+"@") && checksFile != nil && rulesObjectID(*checksFile) == id {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sha": id, "size": len(*checksFile), "encoding": "base64",
				"content": base64.StdEncoding.EncodeToString([]byte(*checksFile)),
			})
			return
		}
	}
	githubtest.Unexpected(g.t, w, r)
}

// rulesFixture is the lines of name, a file of the results read's testdata
// (internal/dispatch/api/testdata) that holds one JSON object a line, each decoded as a T: a check
// run as GitHub listed it at a head (map[string]any), or a workflow run (rulesWorkflowRun).
func rulesFixture[T any](t *testing.T, name string) []T {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "dispatch", "api", "testdata", name))
	if err != nil {
		t.Fatalf("read the fixture %s: %v", name, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	// Each number is served as GitHub wrote it.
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
