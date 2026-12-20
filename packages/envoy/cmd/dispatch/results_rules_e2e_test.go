//go:build e2e

package main

// The live proof of INFRA-7388's checks c-pass-control-surface, c-ci-app-surface,
// c-name-map-surface and c-owner-repo-surface, and the harness of its other result-rule tests
// (results_rules_*_e2e_test.go): each test starts this checkout's envoy-dispatch on a Postgres
// database of its own and this checkout's listener beside it, both on a NATS server of their own
// that holds the stream ENVOY_NOTIFICATIONS, with a GitHub App whose every call goes to a loopback
// GitHub that answers only the requests the test plans for, and drives the server with this
// checkout's dispatch command, which bun runs as an agent session on the shared agent token. The
// harness posts each check_run, check_suite, workflow_run and workflow_job webhook, signed, to the
// listener as GitHub posts it (postCheckRun, postCheckSuite, postWorkflowRun, postWorkflowJob). The
// listener publishes each delivery's copy on GitHub's lane, and the server's CI intake applies the
// copy to Dispatch's CI record in Postgres, the one source dispatch results, the check states
// settler and the merge bot's gate read a head's CI from. They ask GitHub nothing for CI
// (requireAskedNothingForCI), and neither the listener's own record nor the CI reconcile feeds
// their answers. A pull request head reaches the server as the Envoy listener hands it a webhook's
// event, on NATS, and the server's delivery intake writes the head row. Each step is one subtest,
// named after what it checks, so a result names the subtest it ran, and none is skipped: a missing
// Postgres or bun fails the test by name.
//
// From packages/envoy, with DISPATCH_TEST_DATABASE_URL naming a Postgres server and this
// checkout's packages/envoy-client holding its Bun dependencies (`bun install --frozen-lockfile
// --ignore-scripts --filter @legion/envoy-client` from the repository root), or
// SERVED_ADDRESSES_E2E_DISPATCH_CLI naming the dispatch.ts of a copy that holds them
// (e2eDispatchCLI):
//
//	go test -tags e2e -count=1 -run '^TestResultsRules' ./cmd/dispatch/

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rulesOwner and rulesName make rulesRepo, the repository whose branch main the architecture
// sources of these tests import and whose CI checks map they read: the projects of the CI tests
// name it as their default repository, so their issues resolve to it and its pull requests are
// attributed to them. rulesOwnRepo is the repository an issue of the repository test names as its
// own, on which the App is not installed.
const (
	rulesOwner   = "acme"
	rulesName    = "widgets"
	rulesRepo    = rulesOwner + "/" + rulesName
	rulesOwnRepo = "acme/gadgets"
)

// rulesSession is the agent session the dispatch command runs as (DISPATCH_SESSION_ID), on the
// shared agent token every test process takes (dispatchTestAgentToken).
const rulesSession = "0195d1a0-7388-7000-8000-0000000073e2"

// The Apps whose check runs the loopback GitHub lists: GitHub Actions, the CI App of a repository
// whose CI checks map names no other; CodeQL's App, which an installation with checks:write lets
// write a run of any name; and another CI App a map can name in app_id.
const (
	rulesActionsApp     = 15368
	rulesActionsAppSlug = "github-actions"
	rulesOtherApp       = 57789
	rulesOtherAppSlug   = "codeql"
	rulesOwnCIApp       = 99999
	rulesOwnCIAppSlug   = "acme-ci"
)

// rulesNegativeControl is the negative control of every check these tests write, and of each pass
// they record.
const rulesNegativeControl = "Broke the check's command and watched its run fail."

// rulesEmptyTree is the id git gives a tree with no entries: the .dispatch/architecture of every
// commit the loopback GitHub serves, which holds no note, so an import reads no note's blob.
const rulesEmptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// rulesBackgroundLeases are the leases of the background loops that call GitHub (the architecture
// import, the CI reconcile and verify loops, the delivery and merge window reconciles and the
// webhook redelivery sweep). Each test holds them from before its first process starts, so the
// loopback GitHub serves no request a test did not make, and an import runs only where a test
// runs `dispatch architecture-sync`.
var rulesBackgroundLeases = []string{
	"architecture-import", "ci-reconcile", "ci-verify", "delivery-reconcile", "merge-window-reconcile", "webhook-redelivery",
}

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
// answers the check runs, check suites and commit status of each head the test gives it (setRuns)
// and its workflow runs (/actions/runs?head_sha=), page by page as GitHub links them, and the
// GraphQL query of the CI rollups a CI reconcile process's first pass sends (serveRollups). The
// results read and the check states settler ask it for none of those: they read Dispatch's CI
// record, which the listener's CI copies feed through the server's CI intake, and a test that gives
// a head runs here gives the results read nothing. Any other request fails the test
// (githubtest.Unexpected). It records every request it is sent (served), and counts each CI read by
// kind (counter, requireAskedNothingForCI).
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
		workflowRuns: map[string][]rulesWorkflowRun{},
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

// rulesCIReads are the kinds of CI read at GitHub (githubtest.Kind) that the results read and the
// check states settler made before they read Dispatch's CI record alone: a commit's check runs,
// check suites, statuses and workflow runs, and GraphQL's rollups, check suites and status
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
		// No head of these tests holds a commit status.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"state": "pending", "sha": strings.TrimSuffix(strings.TrimPrefix(rest, "/commits/"), "/status"), "total_count": 0, "statuses": []any{},
		})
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

// serveRollups answers GitHub's GraphQL query of commits' CI rollups: field h<i> names its
// repository's owner, its name and its commit in the variables o<i>, n<i> and s<i>, from h0 on, and
// answers the commit's statusCheckRollup from the runs setRuns gave it: null where it has none,
// PENDING where one has not completed, else FAILURE where one failed (rulesFailed), else SUCCESS.
// Check suites and commit statuses are no part of it: no head of these tests holds a status.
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

// rulesServer is the envoy-dispatch process of a test, its database, which holds Dispatch's CI
// record, the loopback GitHub its App calls, the listener beside it, whose CI copies the process's
// CI intake applies to that record, and what the test drives it with: a NATS client that publishes
// as the Envoy listener does, this checkout's dispatch command, and the connection that holds the
// leases of the background loops that call GitHub (holdBackgroundLeases).
type rulesServer struct {
	process   *dispatchProcess
	database  *store.Store
	github    *rulesGitHub
	listener  *rulesListener
	natsURL   string
	publisher *bus.Client
	leases    *pgx.Conn
	// env is the process's GitHub App, which another process of the same database takes too
	// (startAnother).
	env      map[string]string
	bun, cli string
}

// startRulesServer is startRulesServerOn this checkout's envoy-dispatch and listener.
func startRulesServer(t *testing.T) *rulesServer {
	t.Helper()
	return startRulesServerOn(t, "", "")
}

// The variables that name the builds of the pull request's base commit, which a test that compares
// the head with the base runs (rulesBaseBinaries).
const (
	rulesBaseDispatchBinEnv = "RESULTS_RULES_BASE_DISPATCH_BIN"
	rulesBaseListenerBinEnv = "RESULTS_RULES_BASE_LISTENER_BIN"
)

// rulesBaseBinaries are the base commit's envoy-dispatch and envoy-listener, which
// RESULTS_RULES_BASE_DISPATCH_BIN and RESULTS_RULES_BASE_LISTENER_BIN name. It fails the test,
// naming each variable that is unset.
func rulesBaseBinaries(t *testing.T) (dispatch, listener string) {
	t.Helper()
	dispatch, listener = os.Getenv(rulesBaseDispatchBinEnv), os.Getenv(rulesBaseListenerBinEnv)
	var unset []string
	for name, value := range map[string]string{rulesBaseDispatchBinEnv: dispatch, rulesBaseListenerBinEnv: listener} {
		if value == "" {
			unset = append(unset, name)
		}
	}
	if len(unset) > 0 {
		slices.Sort(unset)
		t.Fatalf("%s unset: each names a build of the pull request's base commit, which this test compares with", strings.Join(unset, " and "))
	}
	return dispatch, listener
}

// startRulesServerOn starts dispatchBinary, an envoy-dispatch ("" builds this checkout's), on a
// Postgres database of its own and listenerBinary, an envoy-listener ("" builds this checkout's),
// beside it (startRulesListenerFrom), both on a NATS server of their own whose buckets a listener
// copies are provisioned (bustest.ProvisionURL, as the operator does before a listener starts),
// with a GitHub App whose calls go to a loopback GitHub (rulesGitHub), once both are healthy, with
// the leases of the background loops that call GitHub held (holdBackgroundLeases). The process's
// CI intake, which needs NATS and no GitHub App, applies each CI copy the listener publishes to
// Dispatch's CI record in the database, and marks owed the check states of each head a copy
// changed: the record is all a results read, the check states settler and the merge bot's gate
// read of a head's CI, and neither the listener's own record nor the CI reconcile writes it. The
// CI reconcile loop ticks each second and a pass of it ends at the test's give-up, so a pass that
// the test lets run (reconcileOnce) starts at once and reads every head it takes up.
func startRulesServerOn(t *testing.T, dispatchBinary, listenerBinary string) *rulesServer {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s names no Postgres server: these tests run envoy-dispatch on a database of their own there", storetest.DatabaseURLEnv)
	}
	bun, cli := e2eDispatchCLI(t)
	github := newRulesGitHub(t)
	github.counter = githubtest.NewCounter(t, githubtest.Spec{Record: github.record, Handle: github.serve})
	githubURL := github.counter.URL()
	database := storetest.Open(t)
	leases := holdBackgroundLeases(t, database.Pool.Config().ConnString())
	_, natsURL := testnats.Start(t)
	bustest.ProvisionURL(t, natsURL, 1)
	env := githubAppEnv(t, githubURL)
	env["DISPATCH_TEST_HOOKS"] = "1"
	env["DISPATCH_TEST_CI_RECONCILE_INTERVAL"] = "1s"
	env["DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE"] = clock.DeadlineAt(testwait.GiveUpAt(t)).String()
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, Env: env, Binary: dispatchBinary, SigningKey: rulesSigningKey})
	logOutputOnFailure(t, "envoy-dispatch", process)
	process.waitHealthy(t)
	listener := startRulesListenerFrom(t, natsURL, listenerBinary, "results-rules")
	publisher, err := bus.Connect([]string{natsURL})
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	return &rulesServer{
		process: process, database: database, github: github, listener: listener, natsURL: natsURL,
		publisher: publisher, leases: leases, env: env, bun: bun, cli: cli,
	}
}

// reconcileOnce lets the CI reconcile run one pass: it gives back the lease ci-reconcile, waits
// for the loop's next tick, within the second, to take it, and asks for the lease again at once,
// which Postgres grants as that pass gives the lease back, so no second pass runs. It answers the
// pass's `msg="ci reconcile pass"` line, once the process has logged it.
func (s *rulesServer) reconcileOnce(t *testing.T) string {
	t.Helper()
	const passLine = `msg="ci reconcile pass"`
	before := len(s.process.logLines(passLine))
	if _, err := s.leases.Exec(t.Context(), `select pg_advisory_unlock($1, hashtext($2))`, blockIndexLeaseNamespace, "ci-reconcile"); err != nil {
		t.Fatalf("give back the lease ci-reconcile: %v", err)
	}
	testwait.Eventually(t, "the CI reconcile loop to take its lease", func() bool {
		var taken bool
		// pg_locks lists the locks of every database of the server, and a test running beside this
		// one holds a lease of the same name on a database of its own.
		err := s.database.Pool.QueryRow(t.Context(), `select exists (select 1 from pg_locks
			where locktype = 'advisory' and granted and objsubid = 2 and classid = $1::int4::oid and objid = hashtext($2)::oid
			and database = (select oid from pg_database where datname = current_database()))`,
			blockIndexLeaseNamespace, "ci-reconcile").Scan(&taken)
		return err == nil && taken || len(s.process.logLines(passLine)) > before
	})
	if _, err := s.leases.Exec(t.Context(), `select pg_advisory_lock($1, hashtext($2))`, blockIndexLeaseNamespace, "ci-reconcile"); err != nil {
		t.Fatalf("take the lease ci-reconcile again: %v", err)
	}
	var lines []string
	testwait.Eventually(t, "the CI reconcile pass to log its line", func() bool {
		lines = s.process.logLines(passLine)
		return len(lines) > before
	})
	t.Logf("the CI reconcile pass: %s", lines[before])
	return lines[before]
}

// startAnother starts a second envoy-dispatch on the server's database, with the same GitHub App
// and signing key and no NATS, once it is healthy.
func (s *rulesServer) startAnother(t *testing.T, label string) *dispatchProcess {
	t.Helper()
	process := startDispatchProcessWith(t, s.database.Pool.Config().ConnString(), dispatchOptions{Env: s.env, SigningKey: rulesSigningKey})
	logOutputOnFailure(t, label, process)
	process.waitHealthy(t)
	return process
}

// rulesSigningKey is the DISPATCH_SIGNING_KEY of every process of a test: processes that serve one
// database refuse to start beside one that signs with another key.
const rulesSigningKey = "results-rules-signing-key"

// rulesWebhookSecret is the secret the listener checks each GitHub delivery's signature with.
const rulesWebhookSecret = "results-rules-webhook-secret"

// rulesListenerAPIToken is the listener's ENVOY_API_TOKEN, which no test call presents.
const rulesListenerAPIToken = "results-rules-listener"

// rulesDeliveries numbers the deliveries the tests post, so each has an id of its own.
var rulesDeliveries atomic.Int64

// rulesListener is this checkout's listener a test started, serving on the loopback port port.
// ci is a client of the test's NATS server that reads Dispatch's CI durable (awaitCIApplied).
type rulesListener struct {
	process *cmdtest.Process
	port    int
	ci      *bus.Client
}

// startRulesListenerFrom starts binary, an envoy-listener ("" builds this checkout's), as machine
// machineID on the NATS server natsURL names, which holds the stream ENVOY_NOTIFICATIONS and the
// buckets a listener copies (startRulesServerOn provisions them), with GitHub's webhooks served
// under rulesWebhookSecret and each CI delivery's copy published on GitHub's lane
// (ENVOY_GITHUB_CI_COPIES=on), once /healthz answers 200, on a loopback port the test holds. Each
// copy reaches Dispatch's CI record through the server's CI intake, so it waits first for the
// intake to make its durable, dispatch-ci, which takes no copy published before it is made.
func startRulesListenerFrom(t *testing.T, natsURL, binary, machineID string) *rulesListener {
	t.Helper()
	if binary == "" {
		binary = cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-listener", Dir: "../listener"})
	}
	ci, err := bus.Connect([]string{natsURL}, bus.WithName("results-rules-ci-barrier-"+machineID))
	if err != nil {
		t.Fatalf("connect the CI barrier's client: %v", err)
	}
	t.Cleanup(ci.Close)
	testwait.Until(t, "Dispatch's CI intake to make its durable "+bus.DispatchCIDurable, func() (string, bool) {
		_, err := ci.JS().ConsumerInfo(bus.Stream, bus.DispatchCIDurable)
		return fmt.Sprint(err), err == nil
	})
	held := cmdtest.HoldPort(t)
	cmd := exec.Command(binary)
	cmd.Dir = t.TempDir()
	cmd.Env = []string{
		"PORT=" + strconv.Itoa(held.Port), "ENVOY_LISTEN_HOST=127.0.0.1", "ENVOY_MACHINE_ID=" + machineID,
		"NATS_URLS=" + natsURL, "ENVOY_API_TOKEN=" + rulesListenerAPIToken,
		"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=" + rulesWebhookSecret, "ENVOY_REVIEWER_APP_ID=1",
		"ENVOY_GITHUB_CI_COPIES=on",
	}
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	listener := &rulesListener{process: cmdtest.Start(t, "the listener "+machineID, cmd), port: held.Port, ci: ci}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the output of the listener:\n%s", listener.process.Output.String())
		}
	})
	testwait.Until(t, "the listener to answer /healthz 200", func() (string, bool) {
		select {
		case <-listener.process.Exited:
			return "the listener exited:\n" + listener.process.Output.String(), true
		default:
		}
		response, err := dispatchTestClient.Get(listener.url("/healthz"))
		if err != nil {
			return err.Error(), false
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return fmt.Sprintf("%d %s", response.StatusCode, body), response.StatusCode == http.StatusOK
	})
	select {
	case <-listener.process.Exited:
		t.Fatalf("the listener exited during its start:\n%s", listener.process.Output.String())
	default:
	}
	// A listener can answer /healthz before its webhook route takes a delivery, which answers 503
	// until then.
	testwait.Until(t, "the listener to take a ping delivery", func() (string, bool) {
		status, answer, err := listener.send(testwait.Context(t), "ping", map[string]any{"zen": "Keep it logically awesome.", "hook_id": 1})
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d %s", status, answer), status >= 200 && status <= 299
	})
	return listener
}

func (l *rulesListener) url(path string) string {
	return "http://127.0.0.1:" + strconv.Itoa(l.port) + path
}

// rulesCIEvents are the GitHub events whose copies Dispatch's CI intake applies to Dispatch's CI
// record (contracts.DispatchCIFilterSubjects).
var rulesCIEvents = []string{
	contracts.GithubWorkflowJob, contracts.GithubWorkflowRun, contracts.GithubCheckRun, contracts.GithubCheckSuite,
	contracts.GithubStatusKind,
}

// postGitHubWebhook posts payload to the listener as GitHub posts a delivery of event
// (sendGitHubWebhook). The post of a delivery of rulesCIEvents returns once Dispatch's record holds
// it (awaitCIApplied).
func (l *rulesListener) postGitHubWebhook(t *testing.T, event string, payload any) {
	t.Helper()
	l.sendGitHubWebhook(t, event, payload)
	if slices.Contains(rulesCIEvents, event) {
		l.awaitCIApplied(t)
	}
}

// sendGitHubWebhook posts payload to the listener as GitHub posts a delivery of event (send), and
// fails the test unless the listener takes it (2xx), which it answers once the stream holds the
// delivery's copy. It does not wait for Dispatch's CI intake: a step that posts several deliveries
// sends each in order and awaits the intake once after the last (awaitCIApplied), since the intake
// applies the copies in the stream's order however many of them one fetch brings, and it fetches
// a lone copy only at the end of a pull's wait.
func (l *rulesListener) sendGitHubWebhook(t *testing.T, event string, payload any) {
	t.Helper()
	status, answer, err := l.send(testwait.Context(t), event, payload)
	if err != nil {
		t.Fatal(err)
	}
	if status < 200 || status > 299 {
		t.Fatalf("the listener answered the %s delivery %d %s, want 2xx", event, status, answer)
	}
}

// awaitCIApplied waits until Dispatch's CI intake has applied every CI copy the stream holds: its
// durable, dispatch-ci, has no copy left to deliver and none awaiting its acknowledgement, which
// the intake sends only once the batch that applied the copy committed. The listener answers a
// delivery 2xx once the stream holds its copy, so Dispatch's record then holds each delivery posted
// before the wait.
func (l *rulesListener) awaitCIApplied(t *testing.T) {
	t.Helper()
	testwait.Until(t, "Dispatch's CI intake to apply every CI copy the stream holds", func() (string, bool) {
		info, err := l.ci.JS().ConsumerInfo(bus.Stream, bus.DispatchCIDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%s holds %d copies to deliver and %d awaiting acknowledgement", bus.DispatchCIDurable, info.NumPending, info.NumAckPending),
			info.NumPending == 0 && info.NumAckPending == 0
	})
}

// send posts payload to the listener as GitHub posts a delivery of event: as JSON, signed with
// rulesWebhookSecret, under a delivery id of its own, and answers the listener's status and body.
func (l *rulesListener) send(ctx context.Context, event string, payload any) (int, []byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, fmt.Errorf("encode the %s delivery: %w", event, err)
	}
	mac := hmac.New(sha256.New, []byte(rulesWebhookSecret))
	mac.Write(body)
	delivery := fmt.Sprintf("results-rules-%d-%d", time.Now().UnixNano(), rulesDeliveries.Add(1))
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, l.url("/webhook/github"), bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Delivery", delivery)
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		return 0, nil, fmt.Errorf("post the %s delivery %s to the listener: %w", event, delivery, err)
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	return response.StatusCode, answer, nil
}

// rulesPullRequests is how a webhook of a run at head of repo names pull request number of repo, or
// none where it is 0: the run's head branch, and its pull_requests.
func rulesPullRequests(repo, head string, number int) (branch string, pullRequests []any) {
	if number == 0 {
		return "main", []any{}
	}
	_, name, _ := strings.Cut(repo, "/")
	branch = fmt.Sprintf("legion/pr-%d", number)
	repository := map[string]any{"name": name, "url": "https://api.github.com/repos/" + repo}
	return branch, []any{map[string]any{
		"number": number, "url": fmt.Sprintf("https://api.github.com/repos/%s/pulls/%d", repo, number),
		"head": map[string]any{"ref": branch, "sha": head, "repo": repository},
		"base": map[string]any{"ref": "main", "sha": rulesObjectID("base of " + head), "repo": repository},
	}}
}

// rulesRepository is repo as a webhook's repository names it.
func rulesRepository(repo string) map[string]any {
	owner, name, _ := strings.Cut(repo, "/")
	return map[string]any{"id": rulesInstallations[repo], "name": name, "full_name": repo, "owner": map[string]any{"login": owner}}
}

// rulesWorkflowRunWebhook is the payload of GitHub's workflow_run delivery of action (requested,
// in_progress or completed) for run, an attempt of a workflow run of repo at head, naming pull
// request pullRequest of repo, or none where it is 0. A caller that needs a field GitHub leaves out
// deletes it from the payload's workflow_run before it posts it (postGitHubWebhook).
func rulesWorkflowRunWebhook(repo, head string, pullRequest int, action string, run rulesWorkflowRun) map[string]any {
	status := run.Status
	if status == "" {
		status = map[string]string{"requested": "queued", "in_progress": "in_progress", "completed": "completed"}[action]
	}
	conclusion := ""
	if status == "completed" {
		conclusion = run.Conclusion
	}
	branch, pullRequests := rulesPullRequests(repo, head, pullRequest)
	repository := rulesRepository(repo)
	return map[string]any{
		"action": action,
		"workflow_run": map[string]any{
			"id": run.ID, "name": path.Base(run.Path), "path": run.Path, "head_sha": head, "head_branch": branch,
			"event": run.Event, "status": status, "conclusion": nullable(conclusion),
			"run_attempt": run.RunAttempt, "run_started_at": nullable(run.RunStartedAt), "check_suite_id": run.CheckSuiteID,
			"pull_requests": pullRequests, "head_repository": repository, "repository": repository,
			"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, run.ID),
		},
		"repository":   repository,
		"installation": map[string]any{"id": rulesInstallations[repo]},
		"sender":       map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
}

// rulesCheckRunWebhook is the payload of GitHub's check_run delivery of action (created or
// completed) for run, a check run as GitHub lists it at head of repo (setRuns' runs, a fixture's
// lines), naming pull request pullRequest of repo, or none where it is 0.
func rulesCheckRunWebhook(repo, head string, pullRequest int, action string, run map[string]any) map[string]any {
	branch, pullRequests := rulesPullRequests(repo, head, pullRequest)
	checkRun := maps.Clone(run)
	suite := map[string]any{"head_branch": branch, "head_sha": head}
	if listed, ok := run["check_suite"].(map[string]any); ok {
		suite["id"] = listed["id"]
	}
	checkRun["head_sha"], checkRun["check_suite"], checkRun["pull_requests"] = head, suite, pullRequests
	return map[string]any{
		"action":       action,
		"check_run":    checkRun,
		"repository":   rulesRepository(repo),
		"installation": map[string]any{"id": rulesInstallations[repo]},
		"sender":       map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
}

// postCheckRun posts the check_run delivery of action for run to the listener
// (rulesCheckRunWebhook, postGitHubWebhook).
func (l *rulesListener) postCheckRun(t *testing.T, repo, head string, pullRequest int, action string, run map[string]any) {
	t.Helper()
	l.postGitHubWebhook(t, "check_run", rulesCheckRunWebhook(repo, head, pullRequest, action, run))
}

// postWorkflowRun posts the workflow_run delivery of action for run to the listener
// (rulesWorkflowRunWebhook, postGitHubWebhook).
func (l *rulesListener) postWorkflowRun(t *testing.T, repo, head string, pullRequest int, action string, run rulesWorkflowRun) {
	t.Helper()
	l.postGitHubWebhook(t, "workflow_run", rulesWorkflowRunWebhook(repo, head, pullRequest, action, run))
}

// postCheckRuns posts each of runs to the listener as GitHub's check_run delivery at head of repo
// for pull request number (sendCheckRuns), and returns once Dispatch's record holds them all
// (awaitCIApplied).
func (l *rulesListener) postCheckRuns(t *testing.T, repo, head string, number int, runs ...map[string]any) {
	t.Helper()
	l.sendCheckRuns(t, repo, head, number, runs...)
	l.awaitCIApplied(t)
}

// sendCheckRuns sends each of runs to the listener as GitHub's check_run delivery at head of repo
// for pull request number, completed where it completed, else created, in order, and does not wait
// for Dispatch's CI intake (sendGitHubWebhook).
func (l *rulesListener) sendCheckRuns(t *testing.T, repo, head string, number int, runs ...map[string]any) {
	t.Helper()
	for _, run := range runs {
		action := "created"
		if run["status"] == "completed" {
			action = "completed"
		}
		l.sendGitHubWebhook(t, "check_run", rulesCheckRunWebhook(repo, head, number, action, run))
	}
}

// postWorkflowRuns posts each of attempts to the listener as GitHub's workflow_run delivery at head
// of repo for pull request number (sendWorkflowRuns), and returns once Dispatch's record holds them
// all (awaitCIApplied).
func (l *rulesListener) postWorkflowRuns(t *testing.T, repo, head string, number int, attempts ...rulesWorkflowRun) {
	t.Helper()
	l.sendWorkflowRuns(t, repo, head, number, attempts...)
	l.awaitCIApplied(t)
}

// sendWorkflowRuns sends each of attempts to the listener as GitHub's workflow_run delivery at head
// of repo, completed where it concluded and in progress where not, listing pull request number, as
// GitHub lists a pull request whose head a run of any event ran at, in order, and does not wait for
// Dispatch's CI intake (sendGitHubWebhook).
func (l *rulesListener) sendWorkflowRuns(t *testing.T, repo, head string, number int, attempts ...rulesWorkflowRun) {
	t.Helper()
	for _, attempt := range attempts {
		action := "completed"
		if attempt.Conclusion == "" {
			action = "in_progress"
		}
		l.sendGitHubWebhook(t, "workflow_run", rulesWorkflowRunWebhook(repo, head, number, action, attempt))
	}
}

// rulesCheckSuite is a check suite of a head, completed, as GitHub's check_suite delivery names it:
// its id, its App (the app object of its runs, as GitHub lists them) and the runs of its newest
// attempt. Dispatch's record holds a suite whole once its completion is current: a GitHub Actions
// suite's workflow_run delivery comes before it.
type rulesCheckSuite struct {
	ID         any
	App        any
	Count      int
	Conclusion string
}

// rulesSuiteClock is the updated_at, in Unix seconds, of the newest check_suite delivery the tests
// built of each suite, by its id (rulesSuiteUpdated).
var rulesSuiteClock = struct {
	sync.Mutex
	last map[string]int64
}{last: map[string]int64{}}

// rulesSuiteUpdated is the updated_at of a new check_suite delivery of suite id: now, to the second,
// as GitHub writes it, or a second past the newest delivery of that suite built before where now is
// not later, as GitHub's updated_at of each later state of a suite is later. Dispatch's record keeps
// the state it holds of a suite against one of the same updated_at and status (cievents'
// compareUpdates), so a second completion of a suite in the same second, a re-run's with its own
// count of runs among them, would change nothing.
func rulesSuiteUpdated(id any) string {
	rulesSuiteClock.Lock()
	defer rulesSuiteClock.Unlock()
	key := fmt.Sprint(id)
	next := max(time.Now().Unix(), rulesSuiteClock.last[key]+1)
	rulesSuiteClock.last[key] = next
	return time.Unix(next, 0).UTC().Format(time.RFC3339)
}

// rulesCheckSuiteWebhook is the payload of GitHub's check_suite delivery of action for suite at head
// of repo, naming pull request pullRequest of repo, or none where it is 0, updated later than any
// delivery of the suite built before it (rulesSuiteUpdated).
func rulesCheckSuiteWebhook(repo, head string, pullRequest int, action string, suite rulesCheckSuite) map[string]any {
	branch, pullRequests := rulesPullRequests(repo, head, pullRequest)
	conclusion := suite.Conclusion
	if conclusion == "" {
		conclusion = "success"
	}
	return map[string]any{
		"action": action,
		"check_suite": map[string]any{
			"id": suite.ID, "head_sha": head, "head_branch": branch, "status": "completed", "conclusion": conclusion,
			"latest_check_runs_count": suite.Count, "app": suite.App, "pull_requests": pullRequests,
			"updated_at": rulesSuiteUpdated(suite.ID),
		},
		"repository":   rulesRepository(repo),
		"installation": map[string]any{"id": rulesInstallations[repo]},
		"sender":       map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
}

// postCheckSuite posts suite's completed check_suite delivery at head of repo for pull request
// pullRequest to the listener (rulesCheckSuiteWebhook, postGitHubWebhook).
func (l *rulesListener) postCheckSuite(t *testing.T, repo, head string, pullRequest int, suite rulesCheckSuite) {
	t.Helper()
	l.postGitHubWebhook(t, "check_suite", rulesCheckSuiteWebhook(repo, head, pullRequest, "completed", suite))
}

// sendCheckSuite sends suite's completed check_suite delivery at head of repo for pull request
// pullRequest to the listener, and does not wait for Dispatch's CI intake (sendGitHubWebhook).
func (l *rulesListener) sendCheckSuite(t *testing.T, repo, head string, pullRequest int, suite rulesCheckSuite) {
	t.Helper()
	l.sendGitHubWebhook(t, "check_suite", rulesCheckSuiteWebhook(repo, head, pullRequest, "completed", suite))
}

// rulesWorkflowJobWebhook is the payload of GitHub's workflow_job delivery of the job whose check
// run is run, a check run of GitHub Actions at head of repo, in attempt, an attempt of its workflow
// run: completed where run completed, else in progress. A job's id is its check run's, so
// Dispatch's record places run in that attempt, as it must each run it counts of a suite whose
// newest attempt is above 1 (cievents.ShortOf).
func rulesWorkflowJobWebhook(repo, head string, attempt rulesWorkflowRun, run map[string]any) map[string]any {
	action := "in_progress"
	if run["status"] == "completed" {
		action = "completed"
	}
	return map[string]any{
		"action": action,
		"workflow_job": map[string]any{
			"id": run["id"], "run_id": attempt.ID, "run_attempt": attempt.RunAttempt, "name": run["name"],
			"workflow_name": path.Base(attempt.Path), "head_sha": head, "status": run["status"], "conclusion": run["conclusion"],
			"started_at": run["started_at"], "completed_at": run["completed_at"], "html_url": run["html_url"],
		},
		"repository":   rulesRepository(repo),
		"installation": map[string]any{"id": rulesInstallations[repo]},
		"sender":       map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
}

// postWorkflowJobs posts the workflow_job delivery of each of runs in attempt at head of repo to the
// listener, in order (rulesWorkflowJobWebhook, sendGitHubWebhook), and returns once Dispatch's
// record holds them all (awaitCIApplied).
func (l *rulesListener) postWorkflowJobs(t *testing.T, repo, head string, attempt rulesWorkflowRun, runs ...map[string]any) {
	t.Helper()
	for _, run := range runs {
		l.sendGitHubWebhook(t, contracts.GithubWorkflowJob, rulesWorkflowJobWebhook(repo, head, attempt, run))
	}
	l.awaitCIApplied(t)
}

// rulesSuitesOf is each check suite runs name, in the order they first name it, with its App and the
// count of runs that name it; a run that names no suite is in none.
func rulesSuitesOf(runs []map[string]any) []rulesCheckSuite {
	var suites []rulesCheckSuite
	index := map[string]int{}
	for _, run := range runs {
		listed, ok := run["check_suite"].(map[string]any)
		if !ok || listed["id"] == nil {
			continue
		}
		key := fmt.Sprint(listed["id"])
		at, seen := index[key]
		if !seen {
			at = len(suites)
			index[key] = at
			suites = append(suites, rulesCheckSuite{ID: listed["id"], App: run["app"]})
		}
		suites[at].Count++
		if rulesFailed(run) {
			suites[at].Conclusion = "failure"
		}
	}
	return suites
}

// postWholeHead sends runs at head of repo for pull request number (sendCheckRuns), each of
// attempts (sendWorkflowRuns), and then each suite the runs name completed (sendCheckSuite), so
// Dispatch's record holds the head with no gap, where each GitHub Actions suite the runs name has
// its workflow run among attempts. It returns once the record holds every delivery
// (awaitCIApplied).
func (l *rulesListener) postWholeHead(t *testing.T, repo, head string, number int, runs []map[string]any, attempts ...rulesWorkflowRun) {
	t.Helper()
	l.sendCheckRuns(t, repo, head, number, runs...)
	l.sendWorkflowRuns(t, repo, head, number, attempts...)
	for _, suite := range rulesSuitesOf(runs) {
		l.sendCheckSuite(t, repo, head, number, suite)
	}
	l.awaitCIApplied(t)
}

// rulesCountedSuite is the one attempt of the pull_request run of .github/workflows/ci.yaml, a
// workflow GitHub counts for a pull request, at the head of pull request number: its check suite
// holds each run of GitHub Actions a test gives no suite of its own (serveHead).
func rulesCountedSuite(number int) rulesWorkflowRun {
	return rulesWorkflowRun{
		ID: 48800000000 + int64(number), CheckSuiteID: 131800000000 + int64(number), Path: ".github/workflows/ci.yaml",
		Event: "pull_request", RunAttempt: 1, RunStartedAt: "2026-12-03T09:00:00Z", Conclusion: "success",
	}
}

// rulesAppSuite is the check suite of App app, another App than GitHub Actions whose id is below
// 100,000, at the head of pull request number: it holds each run of that App a test gives no suite
// of its own (serveHead), as GitHub makes one suite for each App that writes checks at a commit.
func rulesAppSuite(number int, app int64) int64 { return 131900000000 + int64(number)*100000 + app }

// serveHead feeds runs, the check runs of head of repo, the head of pull request number, to
// Dispatch's CI record whole, as GitHub's webhooks deliver them (postWholeHead): each run of GitHub
// Actions that names no check suite stands in the head's counted suite (rulesCountedSuite), started
// a minute after it, and each run of another App that names none in that App's suite of the head
// (rulesAppSuite); each run is posted as its check_run delivery, the counted suite's run as its
// workflow_run delivery, which says GitHub counts its runs for the pull request, and each suite then
// as its completed check_suite delivery, which counts the runs of it among runs. A later call for
// the same head gives every run of each suite again. It answers the runs as GitHub lists them. The
// loopback GitHub is given none of them: the results read and the check states settler read the
// record alone.
func (s *rulesServer) serveHead(t *testing.T, repo, head string, number int, runs ...map[string]any) []map[string]any {
	t.Helper()
	suite := rulesCountedSuite(number)
	listed := make([]map[string]any, len(runs))
	for index, run := range runs {
		listed[index] = run
		if _, named := run["check_suite"]; named {
			continue
		}
		app, _ := run["app"].(map[string]any)
		appID, err := strconv.ParseInt(fmt.Sprint(app["id"]), 10, 64)
		if err != nil {
			t.Fatalf("check run %v names no App id: %v", run["id"], err)
		}
		listed[index] = maps.Clone(run)
		if appID != rulesActionsApp {
			listed[index]["check_suite"] = map[string]any{"id": rulesAppSuite(number, appID)}
			continue
		}
		listed[index]["check_suite"] = map[string]any{"id": suite.CheckSuiteID}
		listed[index]["started_at"] = "2026-12-03T09:01:00Z"
	}
	s.listener.postWholeHead(t, repo, head, number, listed, suite)
	return listed
}

// ciSettled waits until each settle the CI of pull request number of rulesRepo at head has asked
// for so far has stored its states, so that a stored state that moves after it has a later cause:
// the listener has published its checks settlement of the head from its own record (the record in
// the listener's CI bucket reads settled_emitted), Dispatch's delivery intake has taken every
// envelope, the settlement's among them, for which it marks issue owed (handleChecksEnvelope),
// Dispatch's CI intake has applied every CI copy, each batch with its marks (awaitCIApplied), and
// issue holds no check states mark, which the settler deletes once it has stored the states it
// read.
func (s *rulesServer) ciSettled(t *testing.T, issue string, number int, head string) {
	t.Helper()
	records := ciStateBucket(t, s.natsURL)
	key := cistore.Key(rulesOwner, rulesName, strconv.Itoa(number), head)
	testwait.Until(t, fmt.Sprintf("the listener to publish its settlement of #%d at %s", number, head), func() (string, bool) {
		entry, err := records.Get(key)
		if err != nil {
			return fmt.Sprintf("read %s: %v", key, err), false
		}
		var state cistore.State
		if err := json.Unmarshal(entry.Value(), &state); err != nil {
			return fmt.Sprintf("decode %s: %v", key, err), false
		}
		return fmt.Sprintf("settled_emitted %t, emitted_count %d", state.SettledEmitted, state.EmittedCount), state.SettledEmitted
	})
	testwait.Until(t, "Dispatch's delivery intake to take every envelope", func() (string, bool) {
		info, err := s.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%s holds %d envelopes to deliver and %d awaiting acknowledgement", bus.DispatchDeliveryDurable, info.NumPending, info.NumAckPending),
			info.NumPending == 0 && info.NumAckPending == 0
	})
	s.listener.awaitCIApplied(t)
	testwait.Until(t, "the check states settler to take every mark of "+issue, func() (string, bool) {
		var marks int
		err := s.database.Pool.QueryRow(t.Context(), `select count(*) from check_states_owed where issue_key = $1`, issue).Scan(&marks)
		return fmt.Sprintf("check_states_owed holds %d marks of %s (%v)", marks, issue, err), err == nil && marks == 0
	})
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

// logOutputOnFailure logs the output of process, called label, when the test fails.
func logOutputOnFailure(t *testing.T, label string, process *dispatchProcess) {
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the output of %s:\n%s", label, process.Output.String())
		}
	})
}

// holdBackgroundLeases takes each of rulesBackgroundLeases on a connection of its own to the
// database databaseURL names, until the test ends, and answers that connection. duty.Exclusive
// skips a pass whose lease another session holds, and a session-level advisory lock is given back
// when its session closes.
func holdBackgroundLeases(t *testing.T, databaseURL string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), databaseURL)
	if err != nil {
		t.Fatalf("connect to hold the background loops' leases: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	for _, name := range rulesBackgroundLeases {
		var taken bool
		if err := conn.QueryRow(t.Context(), `select pg_try_advisory_lock($1, hashtext($2))`, blockIndexLeaseNamespace, name).Scan(&taken); err != nil || !taken {
			t.Fatalf("take the lease %s: taken %v, %v", name, taken, err)
		}
	}
	return conn
}

// rulesCLIRun is one run of the dispatch command: its exit code and what it wrote to each stream.
type rulesCLIRun struct {
	code           int
	stdout, stderr string
}

// said is everything the run wrote, stdout then stderr.
func (r rulesCLIRun) said() string { return strings.TrimSpace(r.stdout + "\n" + r.stderr) }

// dispatch is dispatchAt the server's own process.
func (s *rulesServer) dispatch(t *testing.T, args ...string) rulesCLIRun {
	t.Helper()
	return s.dispatchAt(t, s.process, args...)
}

// dispatchAt runs this checkout's dispatch command with args against process (runDispatch), and
// logs what it said.
func (s *rulesServer) dispatchAt(t *testing.T, process *dispatchProcess, args ...string) rulesCLIRun {
	t.Helper()
	run, err := s.runDispatch(testwait.Context(t), t.TempDir(), process, args...)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("dispatch %s: exit %d:\n%s", strings.Join(args, " "), run.code, run.said())
	return run
}

// runDispatch runs this checkout's dispatch command with args against process, as rulesSession
// on the shared agent token, in home, which keeps no transpiler cache. It touches no test, so a
// goroutine may call it.
func (s *rulesServer) runDispatch(ctx context.Context, home string, process *dispatchProcess, args ...string) (rulesCLIRun, error) {
	cmd := exec.CommandContext(ctx, s.bun, append([]string{s.cli}, args...)...)
	cmd.Dir = home
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "TMPDIR=" + home,
		"BUN_RUNTIME_TRANSPILER_CACHE_PATH=0",
		"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=" + rulesSession,
		"DISPATCH_URL=" + process.url(""), "DISPATCH_TOKEN=" + dispatchTestAgentToken,
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if cmd.ProcessState == nil {
		return rulesCLIRun{}, fmt.Errorf("dispatch %s did not run: %w", strings.Join(args, " "), err)
	}
	return rulesCLIRun{code: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}, nil
}

// sync is syncRepo of rulesRepo's main.
func (s *rulesServer) sync(t *testing.T, project, commit string) {
	t.Helper()
	s.syncRepo(t, project, rulesRepo, "main", commit)
}

// syncRepo runs `dispatch architecture-sync` of project, whose one source imports repo's branch,
// and fails the test unless it synced commit.
func (s *rulesServer) syncRepo(t *testing.T, project, repo, branch, commit string) {
	t.Helper()
	run := s.dispatch(t, "architecture-sync", "--project", project)
	if want := fmt.Sprintf("Synced %s architecture from %s@%s: commit %s", project, repo, branch, commit); run.code != 0 || !strings.Contains(run.stdout, want) {
		t.Fatalf("dispatch architecture-sync exited %d, want 0 and %q:\n%s", run.code, want, run.said())
	}
}

// importFrom is importRepo of rulesRepo's main.
func (s *rulesServer) importFrom(t *testing.T, project string) {
	t.Helper()
	s.importRepo(t, project, rulesRepo, "main")
}

// importRepo makes repo's branch an architecture source of project. The test points that branch at
// a commit first (rulesGitHub.setBranchOf), since the save reads it.
func (s *rulesServer) importRepo(t *testing.T, project, repo, branch string) {
	t.Helper()
	s.process.call(t, http.MethodPut, "/api/v1/projects/"+project+"/architecture-sources/"+repo, `{"branch":"`+branch+`"}`, http.StatusOK)
}

// rulesResult is one result of a check as these tests read it.
type rulesResult struct {
	ID              string `json:"id"`
	IssueKey        string `json:"issue_key"`
	Verdict         string `json:"verdict"`
	NegativeControl string `json:"negative_control"`
	Actor           struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"actor"`
}

// rulesCheck is one check of a results answer as these tests read it: its block id, its repo
// (nil where the answer carries none), its ci member, its results, and the subjects of its
// pass_stands, one for each head it is read at (rulesSubjectState).
type rulesCheck struct {
	BlockID    string         `json:"block_id"`
	Repo       *string        `json:"repo"`
	CI         *model.CheckCI `json:"ci"`
	Results    []rulesResult  `json:"results"`
	PassStands struct {
		Subjects []model.PassStandsSubject `json:"subjects"`
	} `json:"pass_stands"`
}

// rulesCheckState is a check's state at one head: its answer, the reason, the roles whose results
// count there and its ci case, as the check states settler stores it (storedState) and as the
// subject of a results answer's pass_stands at that head gives it (rulesSubjectState).
type rulesCheckState struct {
	Answer, Reason, CICase string
	Roles                  []string
}

// equal says whether s and other name one state, their roles in any order.
func (s rulesCheckState) equal(other rulesCheckState) bool {
	sorted := func(roles []string) []string { return slices.Sorted(slices.Values(roles)) }
	return s.Answer == other.Answer && s.Reason == other.Reason && s.CICase == other.CICase &&
		slices.Equal(sorted(s.Roles), sorted(other.Roles))
}

// rulesSubjectState is the state of check at head, the subject of its pass_stands whose basis
// names that commit, and false where none does.
func rulesSubjectState(check rulesCheck, head string) (rulesCheckState, bool) {
	for _, subject := range check.PassStands.Subjects {
		if subject.Basis.Commit != head {
			continue
		}
		state := rulesCheckState{Answer: subject.Answer, Reason: subject.Reason, Roles: subject.Roles}
		if subject.CI != nil {
			state.CICase = subject.CI.Case
		}
		return state, true
	}
	return rulesCheckState{}, false
}

// storedState is the state of check of issue at head of repo, whose name it compares without
// case, as the check states settler last stored it, and false where it stored none.
func (s *rulesServer) storedState(t *testing.T, issue, repo, head, check string) (rulesCheckState, bool) {
	t.Helper()
	var state rulesCheckState
	err := s.database.Pool.QueryRow(t.Context(), `select state, reason, ci_case, roles from check_states
		where issue_key = $1 and lower(repo) = lower($2) and head_sha = $3 and check_block_id = $4`,
		issue, repo, head, check).Scan(&state.Answer, &state.Reason, &state.CICase, &state.Roles)
	if errors.Is(err, pgx.ErrNoRows) {
		return rulesCheckState{}, false
	}
	if err != nil {
		t.Fatalf("read the stored state of %s of %s at %s: %v", check, issue, head, err)
	}
	return state, true
}

// rulesStateWant is the state Want the check states settler is to store for Check of Issue at Head
// of Repo.
type rulesStateWant struct {
	Issue, Repo, Head, Check string
	Want                     rulesCheckState
}

// requireStoredStates waits, until testwait's give-up at the test binary's deadline, for the
// settler to store each of wants, and fails the test naming each it has not, with what it stored.
func (s *rulesServer) requireStoredStates(t *testing.T, wants ...rulesStateWant) {
	t.Helper()
	unmet := testwait.Until(t, "the check states settler to store each state the test wants", func() ([]string, bool) {
		var unmet []string
		for _, want := range wants {
			stored, found := s.storedState(t, want.Issue, want.Repo, want.Head, want.Check)
			if !found || !stored.equal(want.Want) {
				unmet = append(unmet, fmt.Sprintf("%s of %s at %s: stored %+v (found %t), want %+v", want.Check, want.Issue, want.Head, stored, found, want.Want))
			}
		}
		return unmet, len(unmet) == 0
	})
	for _, line := range unmet {
		t.Errorf("the stored state of %s", line)
	}
}

// rulesReadWant is the state the check states settler is to store for read, a check of issue as a
// results answer gave it, at head of repo: the state of its pass_stands subject there
// (rulesSubjectState). It fails the test where read names no subject at head.
func rulesReadWant(t *testing.T, issue, repo, head string, read rulesCheck) rulesStateWant {
	t.Helper()
	state, found := rulesSubjectState(read, head)
	if !found {
		t.Errorf("check %s of %s names no pass_stands subject at %s: %+v", read.BlockID, issue, head, read.PassStands.Subjects)
	}
	return rulesStateWant{Issue: issue, Repo: repo, Head: head, Check: read.BlockID, Want: state}
}

// requireStoredAsRead fails the test unless the check states settler stores for check of issue at
// head of repo the state dispatch results reads it at there (rulesReadWant).
func (s *rulesServer) requireStoredAsRead(t *testing.T, issue, repo, head, check string) {
	t.Helper()
	s.requireStoredStates(t, rulesReadWant(t, issue, repo, head, s.results(t, issue, check, "")))
}

// rulesChecks decodes the checks of a results answer, body, which holds them under list, and
// answers the one whose block id is id, failing the test where it holds none.
func rulesChecks(t *testing.T, body, list, id string) rulesCheck {
	t.Helper()
	var answer map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("decode the results answer: %v:\n%s", err, body)
	}
	var checks []rulesCheck
	if err := json.Unmarshal(answer[list], &checks); err != nil {
		t.Fatalf("decode the %s of the results answer: %v:\n%s", list, err, body)
	}
	for _, check := range checks {
		if check.BlockID == id {
			return check
		}
	}
	t.Fatalf("the results answer holds no check %s:\n%s", id, body)
	return rulesCheck{}
}

// results is check id of issue as `dispatch results --issue <issue> --json` reads it, with --at
// at where at is not empty.
func (s *rulesServer) results(t *testing.T, issue, id, at string) rulesCheck {
	t.Helper()
	args := []string{"results", "--issue", issue, "--json"}
	if at != "" {
		args = append(args, "--at", at)
	}
	run := s.dispatch(t, args...)
	if run.code != 0 {
		t.Fatalf("dispatch %s exited %d:\n%s", strings.Join(args, " "), run.code, run.said())
	}
	return rulesChecks(t, run.stdout, "checks", id)
}

// storedResults is check id of issue as GET /api/v1/issues/{issue}/results answers the test's
// person, for a step that reads what a write stored.
func (s *rulesServer) storedResults(t *testing.T, issue, id string) rulesCheck {
	t.Helper()
	return rulesChecks(t, string(s.process.call(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", "", http.StatusOK)), "checks", id)
}

// project creates project key and, where repo is not empty, names repo its default repository.
func (s *rulesServer) project(t *testing.T, key, repo string) {
	t.Helper()
	s.process.createProject(t, key, "Results rules "+key)
	if repo != "" {
		s.process.call(t, http.MethodPut, "/api/v1/projects/"+key+"/default-repository", encodedBody(t, map[string]string{"repo": repo}), http.StatusOK)
	}
}

// issue is issueUnder with no parent.
func (s *rulesServer) issue(t *testing.T, project, title, repo, verification string) string {
	t.Helper()
	return s.issueUnder(t, project, title, repo, "", verification)
}

// issueUnder creates an issue of project titled title, whose own repository is repo where repo is
// not empty, under parent where parent is not empty, with verification as its Verification
// document, and answers its key.
func (s *rulesServer) issueUnder(t *testing.T, project, title, repo, parent, verification string) string {
	t.Helper()
	fields := map[string]any{"project": project, "title": title, "spec": "A spec of " + title + ".\n", "force": true}
	if repo != "" {
		fields["repo"] = repo
	}
	if parent != "" {
		fields["parent"] = parent
	}
	var created struct {
		Key string `json:"key"`
	}
	answer := s.process.call(t, http.MethodPost, "/api/v1/issues", encodedBody(t, fields), http.StatusCreated)
	if err := json.Unmarshal(answer, &created); err != nil || created.Key == "" {
		t.Fatalf("create issue %q: %v: %s", title, err, answer)
	}
	s.process.call(t, http.MethodPost, "/api/v1/issues/"+created.Key+"/artifacts",
		encodedBody(t, map[string]string{"name": "verification.md", "content": verification}), http.StatusCreated)
	return created.Key
}

// rulesCheckBlock is check block id with words and attributes, each attribute followed by a
// space, as markdown writes it, naming rulesNegativeControl.
func rulesCheckBlock(id, attributes, words string) string {
	return fmt.Sprintf(":::check{#%s %snegative_control=%q}\n%s\n:::\n\n", id, attributes, rulesNegativeControl, words)
}

// openPullRequest is openPullRequestAt now.
func (s *rulesServer) openPullRequest(t *testing.T, issue, repo string, number int, head string) {
	t.Helper()
	s.openPullRequestAt(t, issue, repo, number, head, time.Now())
}

// openPullRequestAt hands the server the event the Envoy listener publishes for a webhook of pull
// request number of repo, opened at head, titled after issue and updated at updatedAt
// (publishGitHubEvent), once Dispatch's delivery intake holds its durable, and waits for the head
// row the intake writes from it, attributed to issue, whose event_at is updatedAt to the second.
// Dispatch serves no webhook route of its own: a pull request's head reaches it as this event,
// through NATS. A test whose CI reconcile pass takes the head up dates it back past
// cireconcile.UnreadGrace.
func (s *rulesServer) openPullRequestAt(t *testing.T, issue, repo string, number int, head string, updatedAt time.Time) {
	t.Helper()
	s.publishPullRequest(t, issue, repo, number, head, updatedAt, map[string]string{"action": "opened", "merged": "false", "state": "open"})
	s.waitForHead(t, issue, repo, number, head, "open", updatedAt)
}

// mergedPullRequest hands the server the event the Envoy listener publishes for a webhook of pull
// request number of repo, closed and merged at head, its final head, and waits for the head row
// the intake writes from it in the state merged, attributed to issue. The event's id is its
// subject's (publishGitHubEvent), so NATS drops it where the test published an event of the
// same pull request before.
func (s *rulesServer) mergedPullRequest(t *testing.T, issue, repo string, number int, head string) {
	t.Helper()
	updatedAt := time.Now()
	s.publishPullRequest(t, issue, repo, number, head, updatedAt, map[string]string{
		"action": "closed", "merged": "true", "state": "closed", "merge_commit_sha": rulesObjectID("merge of " + head),
	})
	s.waitForHead(t, issue, repo, number, head, "merged", updatedAt)
}

// publishPullRequest publishes the event of pull request number of repo at head, titled after
// issue and updated at updatedAt, with fields, once Dispatch's delivery intake holds its durable.
func (s *rulesServer) publishPullRequest(t *testing.T, issue, repo string, number int, head string, updatedAt time.Time, fields map[string]string) {
	t.Helper()
	testwait.Eventually(t, "Dispatch's delivery intake to hold its durable", func() bool {
		info, err := s.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && info.PushBound
	})
	owner, name, _ := strings.Cut(repo, "/")
	payload := map[string]string{
		"kind": "pr", "repo": repo,
		"number": strconv.Itoa(number), "title": issue + " the results rules e2e run", "body": "",
		"head_ref": "legion/" + strings.ToLower(issue), "head_repo": repo, "head_sha": head, "base_ref": "main",
		"url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), "updated_at": updatedAt.UTC().Format(time.RFC3339),
	}
	maps.Copy(payload, fields)
	publishGitHubEvent(t, s.publisher, contracts.GithubResourceSubject(owner, name, "pr", strconv.Itoa(number)), payload)
}

// waitForHead waits for the head row of pull request number of repo at head, in state, attributed
// to issue, whose event_at is eventAt to the second.
func (s *rulesServer) waitForHead(t *testing.T, issue, repo string, number int, head, state string, eventAt time.Time) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("the %s head row of %s#%d at %s, attributed to %s", state, repo, number, head, issue), func() bool {
		var held bool
		err := s.database.Pool.QueryRow(t.Context(),
			`select exists (select 1 from pull_request_heads where repo = $1 and number = $2 and issue_key = $3 and state = $4
				and head_sha = $5 and event_at = $6)`,
			repo, number, issue, state, head, eventAt.UTC().Truncate(time.Second)).Scan(&held)
		return err == nil && held
	})
}

// requireCI fails the test unless check's ci member reads state for the case ciCase at commit,
// naming the derived result result ("" for none).
func requireCI(t *testing.T, check rulesCheck, state, ciCase, commit, result string) {
	t.Helper()
	if check.CI == nil {
		t.Fatalf("check %s carries no ci member, want %s (%s) at %s", check.BlockID, state, ciCase, commit)
	}
	t.Logf("check %s: ci %s (%s) at %s, result %q: %s", check.BlockID, check.CI.State, check.CI.Case, check.CI.Commit, check.CI.Result, check.CI.Detail)
	if check.CI.State != state || check.CI.Case != ciCase || check.CI.Commit != commit || check.CI.Result != result {
		t.Errorf("check %s reads ci %s (%s) at %s with result %q, want %s (%s) at %s with result %q",
			check.BlockID, check.CI.State, check.CI.Case, check.CI.Commit, check.CI.Result, state, ciCase, commit, result)
	}
}

// requireDetail fails the test unless check's ci detail holds each of parts.
func requireDetail(t *testing.T, check rulesCheck, parts ...string) {
	t.Helper()
	if check.CI == nil {
		return
	}
	for _, part := range parts {
		if !strings.Contains(check.CI.Detail, part) {
			t.Errorf("check %s's detail %q does not name %q", check.BlockID, check.CI.Detail, part)
		}
	}
}

// requireDerived fails the test unless check holds id, the result derived from a run or runs at a
// head, with verdict, named after the App whose slug is app. A check read at two heads holds the
// result derived at each of them.
func requireDerived(t *testing.T, check rulesCheck, id, verdict, app string) {
	t.Helper()
	for _, result := range check.Results {
		if result.ID != id {
			continue
		}
		if result.Verdict != verdict || result.Actor.ID != app {
			t.Errorf("check %s's result %s is a %s by %s %s, want a %s by %s", check.BlockID, id, result.Verdict,
				result.Actor.Kind, result.Actor.ID, verdict, app)
		}
		return
	}
	t.Errorf("check %s holds %+v, want among them the result %s", check.BlockID, check.Results, id)
}

// rulesResultRoute is one writer of a role's result: its path for an issue, and the status it
// answers a result it takes.
type rulesResultRoute struct {
	name, path string
	took       int
}

// rulesResultRoutes are the four writers of a role's result: the record and its dry run, in each
// version of the API.
var rulesResultRoutes = []rulesResultRoute{
	{"v1 POST results", "/api/v1/issues/%s/results", http.StatusCreated},
	{"v2 POST results", "/api/v2/issues/%s/results", http.StatusCreated},
	{"v1 POST results dry-run", "/api/v1/issues/%s/results/dry-run", http.StatusOK},
	{"v2 POST results dry-run", "/api/v2/issues/%s/results/dry-run", http.StatusOK},
}

// postResult sends the test's person's result of check, verdict at commit, to route for issue,
// with negative_control where control is not nil, and answers what the server answered.
func (s *rulesServer) postResult(t *testing.T, route rulesResultRoute, issue, check, verdict, commit string, control *string) httpAnswer {
	t.Helper()
	body := map[string]any{"check": check, "verdict": verdict, "commit": commit}
	if control != nil {
		body["negative_control"] = *control
	}
	return s.process.send(t, http.MethodPost, fmt.Sprintf(route.path, issue), encodedBody(t, body), asUser(dispatchTestLogin))
}

// requireRefusal fails the test unless answer is status with code.
func requireRefusal(t *testing.T, answer httpAnswer, status int, code string) {
	t.Helper()
	if answer.status != status || answer.code() != code {
		t.Errorf("the answer is %d %s, want %d %s: %s", answer.status, answer.code(), status, code, answer.body)
	}
}

// The check c-pass-control-surface: each writer of a role's result refuses a pass whose
// negative_control is absent, empty or spaces alone, 400 NEGATIVE_CONTROL_REQUIRED, whatever the
// check's when, after UNKNOWN_CHECK, and on a closed issue after ISSUE_CLOSED for a before_merge
// check; it takes a fail with no control and a pass with one; and dispatch result meets the same
// refusal with and without --dry-run. The issues' project names no repository, so a record asks
// GitHub nothing about the commit (readResultRequest).
func TestResultsRulesRefuseAPassWithNoNegativeControl(t *testing.T) {
	t.Parallel()
	server := startRulesServer(t)
	server.project(t, "RRN", "")
	checks := []struct{ id, attributes, when string }{
		{"c-before", `when="before_merge" `, "before_merge"},
		{"c-after", `when="after_merge" `, "after_merge"},
		{"c-default", `when="default_branch" `, "default_branch"},
		{"c-none", "", "no when"},
	}
	var verification strings.Builder
	for _, check := range checks {
		verification.WriteString(rulesCheckBlock(check.id, check.attributes, "The server builds at the head."))
	}
	open := server.issue(t, "RRN", "A pass names its negative control", "", verification.String())
	closed := server.issue(t, "RRN", "A closed issue refuses a pass with no control", "", verification.String())
	server.process.call(t, http.MethodPatch, "/api/v1/issues/"+closed, `{"status":"done"}`, http.StatusOK)
	const commit = "7388000000000000000000000000000000000001"
	empty, spaces, control := "", "   ", rulesNegativeControl
	noControls := []struct {
		name    string
		control *string
	}{{"absent", nil}, {"empty", &empty}, {"spaces alone", &spaces}}
	// A dry run stores nothing whatever it answers, so only a refusal by a route or a command that
	// stores can show that the refused pass left no result.
	requireNoResults := func(t *testing.T, issue, id string) {
		t.Helper()
		if check := server.storedResults(t, issue, id); len(check.Results) != 0 {
			t.Errorf("check %s of %s holds %+v after the refused call, want no result", id, issue, check.Results)
		}
	}

	for _, route := range rulesResultRoutes {
		for _, check := range checks {
			for _, missing := range noControls {
				t.Run(fmt.Sprintf("%s refuses a pass of the %s check whose negative_control is %s with 400 NEGATIVE_CONTROL_REQUIRED", route.name, check.when, missing.name), func(t *testing.T) {
					requireRefusal(t, server.postResult(t, route, open, check.id, "pass", commit, missing.control), http.StatusBadRequest, "NEGATIVE_CONTROL_REQUIRED")
					if route.took == http.StatusCreated {
						requireNoResults(t, open, check.id)
					}
				})
			}
		}
	}

	for _, route := range rulesResultRoutes {
		t.Run(route.name+" answers a pass with no negative_control of an unknown check 400 UNKNOWN_CHECK", func(t *testing.T) {
			requireRefusal(t, server.postResult(t, route, open, "c-missing", "pass", commit, nil), http.StatusBadRequest, "UNKNOWN_CHECK")
		})
	}

	for _, route := range rulesResultRoutes[:2] {
		t.Run(route.name+" on a closed issue answers a pass with no negative_control of the before_merge check 409 ISSUE_CLOSED", func(t *testing.T) {
			requireRefusal(t, server.postResult(t, route, closed, "c-before", "pass", commit, nil), http.StatusConflict, "ISSUE_CLOSED")
			requireNoResults(t, closed, "c-before")
		})
		for _, check := range checks[1:3] {
			t.Run(fmt.Sprintf("%s on a closed issue refuses a pass of the %s check with no negative_control with 400 NEGATIVE_CONTROL_REQUIRED", route.name, check.when), func(t *testing.T) {
				requireRefusal(t, server.postResult(t, route, closed, check.id, "pass", commit, nil), http.StatusBadRequest, "NEGATIVE_CONTROL_REQUIRED")
				requireNoResults(t, closed, check.id)
			})
		}
	}

	for _, check := range checks {
		pass := []string{"result", "--issue", open, "--check", check.id, "--verdict", "pass", "--commit", commit}
		for _, dryRun := range []bool{false, true} {
			args, with := pass, ""
			if dryRun {
				args, with = slices.Concat(pass, []string{"--dry-run"}), " and --dry-run"
			}
			t.Run(fmt.Sprintf("dispatch result --verdict pass of the %s check with no --negative-control%s is refused NEGATIVE_CONTROL_REQUIRED", check.when, with), func(t *testing.T) {
				run := server.dispatch(t, args...)
				if run.code == 0 || !strings.Contains(run.said(), "NEGATIVE_CONTROL_REQUIRED") {
					t.Errorf("dispatch %s exited %d, want a refusal naming NEGATIVE_CONTROL_REQUIRED:\n%s", strings.Join(args, " "), run.code, run.said())
				}
				if !dryRun {
					requireNoResults(t, open, check.id)
				}
			})
		}
	}

	for _, route := range rulesResultRoutes {
		for _, check := range checks {
			for _, row := range []struct {
				verdict string
				control *string
				what    string
			}{{"fail", nil, "a fail with no negative_control"}, {"pass", &control, "a pass with a negative_control"}} {
				t.Run(fmt.Sprintf("%s takes %s of the %s check", route.name, row.what, check.when), func(t *testing.T) {
					answer := server.postResult(t, route, open, check.id, row.verdict, commit, row.control)
					if answer.status != route.took {
						t.Fatalf("the answer is %d %s, want %d: %s", answer.status, answer.code(), route.took, answer.body)
					}
					if route.took != http.StatusCreated {
						return
					}
					var recorded struct {
						Result rulesResult `json:"result"`
					}
					if err := json.Unmarshal(answer.body, &recorded); err != nil {
						t.Fatalf("decode the record's answer: %v: %s", err, answer.body)
					}
					want := ""
					if row.control != nil {
						want = *row.control
					}
					if recorded.Result.Verdict != row.verdict || recorded.Result.NegativeControl != want {
						t.Errorf("the record holds a %s with negative_control %q, want a %s with %q", recorded.Result.Verdict, recorded.Result.NegativeControl, row.verdict, want)
					}
				})
			}
		}
	}

	t.Run("dispatch result --verdict pass of the after_merge check with --negative-control is recorded", func(t *testing.T) {
		run := server.dispatch(t, "result", "--issue", open, "--check", "c-after", "--verdict", "pass", "--commit", commit, "--negative-control", rulesNegativeControl)
		if want := fmt.Sprintf("Recorded pass for check c-after of %s at %s", open, commit); run.code != 0 || !strings.Contains(run.stdout, want) {
			t.Fatalf("dispatch result with --negative-control exited %d, want 0 and %q:\n%s", run.code, want, run.said())
		}
		held := server.storedResults(t, open, "c-after").Results
		if !slices.ContainsFunc(held, func(result rulesResult) bool {
			return result.Verdict == "pass" && result.NegativeControl == rulesNegativeControl && result.Actor.ID == rulesSession
		}) {
			t.Errorf("check c-after holds %+v, want among them the session's pass naming the negative control %q", held, rulesNegativeControl)
		}
	})
}

// The check c-ci-app-surface: at a head where the only run named as a check's ci_check is another
// App's, dispatch results reads the check absent, naming that App, and once GitHub Actions' run of
// that name is there too, though its id is the lower, it reads the pass that run derives. Once the
// repository's CI checks map names App 57789 for CodeQL in apps, that App's run proves the check
// of CodeQL and GitHub Actions' run of the name does not; once the map names another App in
// app_id, that App's run decides each other name. Each head is the head of the one pull request of
// an issue of its own, each of its runs is a run of that head alone, under an id of its own, as
// GitHub's are, and its runs reach Dispatch's CI record whole, through the listener's CI copies, as
// GitHub's webhooks deliver them (serveHead), so the stored check state of each row reads as
// dispatch results reads it. The branch first points at a commit whose map names no App,
// so an import at any moment before the first sync changes no step's answer. The loopback GitHub
// is given no run: every answer comes from the record, and the last step fails where a results read
// or a settle reads CI at GitHub (a check-runs, check-suites, status or workflow-runs request, or a
// GraphQL rollup), as the read before Dispatch's record did.
func TestResultsRulesCountOnlyTheCIAppsRun(t *testing.T) {
	t.Parallel()
	server := startRulesServer(t)
	const (
		job     = "build / test"
		codeQL  = "CodeQL"
		noApps  = "7388000000000000000000000000000000000a01"
		apps    = "7388000000000000000000000000000000000a02"
		ownCIID = "7388000000000000000000000000000000000a03"
	)
	server.github.setMain(noApps, "app_id: 15368\n")
	server.project(t, "RRA", rulesRepo)
	server.importFrom(t, "RRA")
	checks := rulesCheckBlock("c-build", fmt.Sprintf("ci_check=%q ", job), "The build job passes at the head.") +
		rulesCheckBlock("c-codeql", fmt.Sprintf("ci_check=%q ", codeQL), "CodeQL finds nothing at the head.")
	actionsBuild := rulesCheckRun(2101, job, "success", rulesActionsApp, rulesActionsAppSlug)
	otherBuild := rulesCheckRun(2102, job, "success", rulesOtherApp, rulesOtherAppSlug)
	codeQLRun := rulesCheckRun(2103, codeQL, "success", rulesOtherApp, rulesOtherAppSlug)
	actionsCodeQL := rulesCheckRun(2104, codeQL, "failure", rulesActionsApp, rulesActionsAppSlug)
	ownCIBuild := rulesCheckRun(2105, job, "failure", rulesOwnCIApp, rulesOwnCIAppSlug)
	// at is run as a run of the head of pull request number: GitHub gives each run of each head an id
	// of its own, and Dispatch's record keeps a run at the head and the suite its first delivery
	// names, taking a delivery of the same id at another head for the same observation of it
	// (cievidence.CompareRun), so the run a later head holds is a new run, whose id is number * 100
	// plus the last two digits of run's.
	at := func(number int, run map[string]any) map[string]any {
		id := int64(number)*100 + run["id"].(int64)%100
		moved := maps.Clone(run)
		moved["id"], moved["html_url"] = id, fmt.Sprintf("https://github.com/%s/runs/%d", rulesRepo, id)
		return moved
	}
	// open makes an issue titled title holding both checks, opens its pull request number at a head
	// of its own, and feeds that head runs (serveHead); it answers the issue and the head.
	open := func(t *testing.T, number int, title string, runs ...map[string]any) (string, string) {
		t.Helper()
		head := fmt.Sprintf("7388%036d", number)
		issue := server.issue(t, "RRA", title, "", checks)
		server.openPullRequest(t, issue, rulesRepo, number, head)
		server.serveHead(t, rulesRepo, head, number, runs...)
		return issue, head
	}
	// read is check of issue at head as dispatch results reads it, once the check states settler
	// stores the same state there (rulesReadWant).
	read := func(t *testing.T, issue, head, check string) rulesCheck {
		t.Helper()
		read := server.results(t, issue, check, "")
		server.requireStoredStates(t, rulesReadWant(t, issue, rulesRepo, head, read))
		return read
	}
	var key, head string

	t.Run("dispatch results and the stored state read the check absent, naming the App, where only another App's run carries its name", func(t *testing.T) {
		key, head = open(t, 21, "A check CI proves counts only its CI App's run", otherBuild)
		check := read(t, key, head, "c-build")
		requireCI(t, check, "no_result", "absent", head, "")
		requireDetail(t, check, fmt.Sprintf("App %d (%s)", rulesOtherApp, rulesOtherAppSlug))
		if len(check.Results) != 0 {
			t.Errorf("check c-build holds %d results, want none", len(check.Results))
		}
	})

	t.Run("dispatch results and the stored state read the check a pass where GitHub Actions' run carries its name", func(t *testing.T) {
		server.serveHead(t, rulesRepo, head, 21, actionsBuild, otherBuild)
		check := read(t, key, head, "c-build")
		requireCI(t, check, "pass", "success", head, "ci-run:2101")
		requireDerived(t, check, "ci-run:2101", "pass", rulesActionsAppSlug)
	})

	t.Run("dispatch results and the stored state read CodeQL's check from GitHub Actions' run while the map names no App for it", func(t *testing.T) {
		server.serveHead(t, rulesRepo, head, 21, actionsBuild, otherBuild, codeQLRun, actionsCodeQL)
		requireCI(t, read(t, key, head, "c-codeql"), "fail", "failure", head, "ci-run:2104")
	})

	t.Run("dispatch architecture-sync imports the commit whose map names App 57789 for CodeQL", func(t *testing.T) {
		server.github.setMain(apps, fmt.Sprintf("app_id: 15368\napps:\n  %s: %d\n", codeQL, rulesOtherApp))
		server.sync(t, "RRA", apps)
	})

	t.Run("dispatch results and the stored state read CodeQL's check a pass from App 57789's run, not GitHub Actions' fail", func(t *testing.T) {
		check := read(t, key, head, "c-codeql")
		requireCI(t, check, "pass", "success", head, "ci-run:2103")
		requireDerived(t, check, "ci-run:2103", "pass", rulesOtherAppSlug)
		requireCI(t, read(t, key, head, "c-build"), "pass", "success", head, "ci-run:2101")
	})

	t.Run("dispatch results and the stored state read CodeQL's check absent, naming GitHub Actions, where only GitHub Actions' run carries its name", func(t *testing.T) {
		issue, actionsOnly := open(t, 22, "Only GitHub Actions' run of CodeQL", at(22, actionsBuild), at(22, actionsCodeQL))
		check := read(t, issue, actionsOnly, "c-codeql")
		requireCI(t, check, "no_result", "absent", actionsOnly, "")
		requireDetail(t, check, fmt.Sprintf("App %d (%s)", rulesActionsApp, rulesActionsAppSlug))
	})

	t.Run("dispatch architecture-sync imports the commit whose map names App 99999 in app_id", func(t *testing.T) {
		server.github.setMain(ownCIID, fmt.Sprintf("app_id: %d\napps:\n  %s: %d\n", rulesOwnCIApp, codeQL, rulesOtherApp))
		server.sync(t, "RRA", ownCIID)
	})

	t.Run("dispatch results and the stored state read the build check from App 99999's run, not GitHub Actions'", func(t *testing.T) {
		issue, ownCI := open(t, 23, "A run of the CI App app_id names", at(23, actionsBuild), ownCIBuild)
		check := read(t, issue, ownCI, "c-build")
		requireCI(t, check, "fail", "failure", ownCI, "ci-run:2105")
		requireDerived(t, check, "ci-run:2105", "fail", rulesOwnCIAppSlug)
	})

	t.Run("dispatch results and the stored state read the build check absent, naming GitHub Actions, where only GitHub Actions' run carries its name", func(t *testing.T) {
		issue, actionsOnly := open(t, 24, "Only GitHub Actions' run of the build", at(24, actionsBuild))
		check := read(t, issue, actionsOnly, "c-build")
		requireCI(t, check, "no_result", "absent", actionsOnly, "")
		requireDetail(t, check, fmt.Sprintf("App %d (%s)", rulesActionsApp, rulesActionsAppSlug))
	})

	t.Run("GitHub was asked nothing for CI: dispatch results and the check states settler read Dispatch's record alone", func(t *testing.T) {
		server.github.requireAskedNothingForCI(t)
	})
}

// The check c-name-map-surface: CI renamed the job a check's ci_check names and split it in two,
// and the repository's .dispatch/ci-checks.yaml maps the old name to the two new ones. The old head
// of the issue's first pull request holds the old job's run beside runs of the new names, one of
// which failed, so it reads the old job's run, before and after the map. At the new head, which
// holds runs of the new names alone, dispatch results reads the check absent while the map
// Dispatch holds names no new job for it; after dispatch architecture-sync imports the commit whose
// file names them, it reads a pass through the map, and a fail once a re-run of one mapped job
// fails. At a head where only one new name has a run, it reads absent, naming the missing name, and
// at a head with a run of neither, naming both; those heads read absent with or without the map.
// At a head whose one run of a new name failed, the check reads absent before the import and a fail
// through the map after it. Each head's runs reach Dispatch's CI record whole, through the
// listener's CI copies, as GitHub's webhooks deliver them (serveHead), so the stored check state of
// each row reads as dispatch results reads it, and the import of the map, which brings no new CI,
// moves the stored state of the new head and of the failed head to the map's answer: before the
// import, the listener's settlement of each head and each settle a CI delivery asked for have
// landed (ciSettled). The re-run's suite counts the one run of its newest attempt, which its
// workflow_job delivery places there (cievents.ShortOf). The branch first points at a commit whose
// file names no new job, so an import at any moment before the sync reads that commit and changes
// no step's answer. The loopback GitHub is given no run, and the last step fails where a results
// read or a settle reads CI at GitHub.
func TestResultsRulesResolveARenamedJobThroughTheMap(t *testing.T) {
	t.Parallel()
	server := startRulesServer(t)
	const (
		oldJob   = "test / test"
		unitJob  = "go / unit"
		raceJob  = "go / race"
		before   = "7388000000000000000000000000000000000c01"
		mapped   = "7388000000000000000000000000000000000c02"
		oldHead  = "7388000000000000000000000000000000000031"
		newHead  = "7388000000000000000000000000000000000032"
		bare     = "7388000000000000000000000000000000000033"
		unitHead = "7388000000000000000000000000000000000034"
		failHead = "7388000000000000000000000000000000000035"
	)
	server.github.setMain(before, "app_id: 15368\n")
	server.project(t, "RRM", rulesRepo)
	server.importFrom(t, "RRM")
	key := server.issue(t, "RRM", "A renamed job resolves through the map", "",
		rulesCheckBlock("c-test", fmt.Sprintf("ci_check=%q ", oldJob), "The test job passes at the head."))
	server.openPullRequest(t, key, rulesRepo, 31, oldHead)
	server.openPullRequest(t, key, rulesRepo, 32, newHead)
	server.openPullRequest(t, key, rulesRepo, 33, bare)
	server.openPullRequest(t, key, rulesRepo, 34, unitHead)
	server.openPullRequest(t, key, rulesRepo, 35, failHead)
	server.serveHead(t, rulesRepo, oldHead, 31, rulesCheckRun(3101, oldJob, "success", rulesActionsApp, rulesActionsAppSlug),
		rulesCheckRun(3102, unitJob, "success", rulesActionsApp, rulesActionsAppSlug),
		rulesCheckRun(3103, raceJob, "failure", rulesActionsApp, rulesActionsAppSlug))
	server.serveHead(t, rulesRepo, newHead, 32, rulesCheckRun(3201, unitJob, "success", rulesActionsApp, rulesActionsAppSlug),
		rulesCheckRun(3202, raceJob, "success", rulesActionsApp, rulesActionsAppSlug))
	server.serveHead(t, rulesRepo, bare, 33, rulesCheckRun(3301, "lint / lint", "success", rulesActionsApp, rulesActionsAppSlug))
	server.serveHead(t, rulesRepo, unitHead, 34, rulesCheckRun(3401, unitJob, "success", rulesActionsApp, rulesActionsAppSlug))
	server.serveHead(t, rulesRepo, failHead, 35, rulesCheckRun(3501, unitJob, "failure", rulesActionsApp, rulesActionsAppSlug))

	t.Run("dispatch results --at the old head reads the old job's run there before the map, as the stored state does", func(t *testing.T) {
		requireCI(t, server.results(t, key, "c-test", oldHead), "pass", "success", oldHead, "ci-run:3101")
		server.requireStoredAsRead(t, key, rulesRepo, oldHead, "c-test")
	})

	t.Run("dispatch results --at the new head reads the renamed job's check absent while the map names no new job, as the stored state does", func(t *testing.T) {
		requireCI(t, server.results(t, key, "c-test", newHead), "no_result", "absent", newHead, "")
		server.requireStoredAsRead(t, key, rulesRepo, newHead, "c-test")
	})

	t.Run("dispatch results --at the head whose one run of a new name failed reads the check absent while the map names no new job, as the stored state does", func(t *testing.T) {
		requireCI(t, server.results(t, key, "c-test", failHead), "no_result", "absent", failHead, "")
		server.requireStoredStates(t, rulesStateWant{Issue: key, Repo: rulesRepo, Head: failHead, Check: "c-test",
			Want: rulesCheckState{Answer: "no", Reason: "no_result", CICase: "absent"}})
	})

	// The listener's settlement of each head's check runs, and each settle a CI delivery asked for,
	// must land before the import: a settle asked for after it would move the stored state with no
	// mark from the map's change.
	for number, head := range map[int]string{31: oldHead, 32: newHead, 33: bare, 34: unitHead, 35: failHead} {
		server.ciSettled(t, key, number, head)
	}

	t.Run("dispatch architecture-sync imports the commit whose .dispatch/ci-checks.yaml maps the old job to the new ones", func(t *testing.T) {
		server.github.setMain(mapped, fmt.Sprintf("app_id: 15368\nchecks:\n  %s:\n    - %s\n    - %s\n", oldJob, unitJob, raceJob))
		server.sync(t, "RRM", mapped)
		imported := server.process.logLines(`msg="dispatch: imported the CI checks map"`, "repo="+rulesRepo, "commit="+mapped)
		t.Logf("the process's lines of the import: %q", imported)
		if len(imported) == 0 {
			t.Errorf("the process logged no line of importing the CI checks map of %s at %s", rulesRepo, mapped)
		}
	})

	t.Run("dispatch results --at the head whose one run of a new name failed reads the check a fail through the map, and the stored state moves to it with no new CI", func(t *testing.T) {
		check := server.results(t, key, "c-test", failHead)
		requireCI(t, check, "fail", "failure", failHead, "ci-run:3501")
		requireDerived(t, check, "ci-run:3501", "fail", rulesActionsAppSlug)
		server.requireStoredAsRead(t, key, rulesRepo, failHead, "c-test")
	})

	t.Run("dispatch results --at the new head reads the renamed job's check a pass through the map, and the stored state moves to it with no new CI", func(t *testing.T) {
		check := server.results(t, key, "c-test", newHead)
		requireCI(t, check, "pass", "success", newHead, "ci-run:3201+3202")
		requireDerived(t, check, "ci-run:3201+3202", "pass", rulesActionsAppSlug)
		if check.CI != nil && check.CI.Run != oldJob {
			t.Errorf("check c-test's ci names the run %q, want the old job %q", check.CI.Run, oldJob)
		}
		server.requireStoredAsRead(t, key, rulesRepo, newHead, "c-test")
	})

	t.Run("dispatch results --at the old head reads the old job's run there after the map, not the mapped runs' fail, as the stored state does", func(t *testing.T) {
		requireCI(t, server.results(t, key, "c-test", oldHead), "pass", "success", oldHead, "ci-run:3101")
		server.requireStoredAsRead(t, key, rulesRepo, oldHead, "c-test")
	})

	t.Run("dispatch results --at the new head reads the check a fail once a re-run of one mapped job fails, as the stored state does", func(t *testing.T) {
		rerun := rulesCountedSuite(32)
		rerun.RunAttempt, rerun.RunStartedAt, rerun.Conclusion = 2, "2026-12-03T10:30:00Z", "failure"
		failed := rulesCheckRun(3203, raceJob, "failure", rulesActionsApp, rulesActionsAppSlug)
		failed["check_suite"] = map[string]any{"id": rerun.CheckSuiteID}
		failed["started_at"], failed["completed_at"] = "2026-12-03T10:31:00Z", "2026-12-03T10:40:00Z"
		// GitHub's latest_check_runs_count counts the check runs of a suite's newest attempt alone,
		// and Dispatch's record counts those its workflow_job deliveries place in that attempt.
		server.listener.postWorkflowRuns(t, rulesRepo, newHead, 32, rerun)
		server.listener.postCheckRuns(t, rulesRepo, newHead, 32, failed)
		server.listener.postWorkflowJobs(t, rulesRepo, newHead, rerun, failed)
		server.listener.postCheckSuite(t, rulesRepo, newHead, 32, rulesSuitesOf([]map[string]any{failed})[0])
		check := server.results(t, key, "c-test", newHead)
		requireCI(t, check, "fail", "failure", newHead, "ci-run:3201+3203")
		requireDerived(t, check, "ci-run:3201+3203", "fail", rulesActionsAppSlug)
		server.requireStoredAsRead(t, key, rulesRepo, newHead, "c-test")
	})

	t.Run("dispatch results --at a head where only go / unit has a run reads the check absent, naming go / race, as the stored state does", func(t *testing.T) {
		check := server.results(t, key, "c-test", unitHead)
		requireCI(t, check, "no_result", "absent", unitHead, "")
		requireDetail(t, check, raceJob)
		server.requireStoredAsRead(t, key, rulesRepo, unitHead, "c-test")
	})

	t.Run("dispatch results --at a head with no run of either mapped name reads the check absent, naming both, as the stored state does", func(t *testing.T) {
		check := server.results(t, key, "c-test", bare)
		requireCI(t, check, "no_result", "absent", bare, "")
		requireDetail(t, check, unitJob, raceJob)
		server.requireStoredAsRead(t, key, rulesRepo, bare, "c-test")
	})

	t.Run("GitHub was asked nothing for CI: dispatch results and the check states settler read Dispatch's record alone", func(t *testing.T) {
		server.github.requireAskedNothingForCI(t)
	})
}

// The check c-owner-repo-surface: GET /api/v1/issues/{key}/results, which dispatch api reads, and
// GET /api/v2/issues/{key}/checks answer repo on each check, the repository its own issue resolves
// to. The project's default repository is acme/widgets. The parent names none, so its check k1
// carries the project's default; the child names acme/gadgets, which differs from it, and its check
// c1 carries that; the grandchild names none under the child, so its check g1 carries the child's.
// The child records a pass against the parent's k1, and k1 still carries the parent's repository.
// An issue of a project with no default repository resolves to none, and its check carries no
// repo. A read of the parent's results at a cut leaves repo out. The child records at the head of a
// pull request attributed to the parent, so the record asks GitHub nothing about the commit
// (refuseUnknownCommit).
func TestResultsRulesNameEachChecksRepository(t *testing.T) {
	t.Parallel()
	server := startRulesServer(t)
	server.project(t, "RRR", rulesRepo)
	server.project(t, "RRU", "")
	parent := server.issue(t, "RRR", "The parent names no repository", "",
		rulesCheckBlock("k1", "", "The parent's work holds."))
	child := server.issueUnder(t, "RRR", "The child names a repository of its own", rulesOwnRepo, parent,
		rulesCheckBlock("c1", "", "The child's work holds."))
	grandchild := server.issueUnder(t, "RRR", "The grandchild names none", "", child,
		rulesCheckBlock("g1", "", "The grandchild's work holds."))
	unresolved := server.issue(t, "RRU", "An issue in no repository", "",
		rulesCheckBlock("n1", "", "Work in no repository holds."))
	const head = "7388000000000000000000000000000000000071"
	server.openPullRequest(t, parent, rulesRepo, 71, head)
	recorded := server.dispatch(t, "result", "--issue", child, "--check", "k1", "--verdict", "pass", "--commit", head, "--negative-control", rulesNegativeControl)
	if recorded.code != 0 {
		t.Fatalf("the child's record of a pass of the parent's k1 exited %d:\n%s", recorded.code, recorded.said())
	}
	rows := []struct {
		issue, check, repo, why string
	}{
		{parent, "k1", rulesRepo, "the project's default repository, not " + rulesOwnRepo + " of the child that recorded its pass"},
		{child, "c1", rulesOwnRepo, "the child's own repository, which differs from the project's default"},
		{grandchild, "g1", rulesOwnRepo, "the child's repository, which the grandchild takes from its parent"},
		{unresolved, "n1", "", "no repository, since its issue resolves to none"},
	}
	reads := []struct {
		name string
		read func(t *testing.T, issue, check string) rulesCheck
	}{
		{"dispatch api reads GET /api/v1/issues/{key}/results", func(t *testing.T, issue, check string) rulesCheck {
			run := server.dispatch(t, "api", "--path", "/api/v1/issues/"+issue+"/results")
			if run.code != 0 {
				t.Fatalf("dispatch api exited %d:\n%s", run.code, run.said())
			}
			return rulesChecks(t, run.stdout, "checks", check)
		}},
		{"GET /api/v2/issues/{key}/checks", func(t *testing.T, issue, check string) rulesCheck {
			return rulesChecks(t, string(server.process.call(t, http.MethodGet, "/api/v2/issues/"+issue+"/checks", "", http.StatusOK)), "items", check)
		}},
	}

	for _, read := range reads {
		for _, row := range rows {
			t.Run(fmt.Sprintf("%s with check %s of %s carrying %s", read.name, row.check, row.issue, row.why), func(t *testing.T) {
				check := read.read(t, row.issue, row.check)
				switch {
				case row.repo == "" && check.Repo != nil:
					t.Errorf("check %s of %s carries repo %s, want none", row.check, row.issue, *check.Repo)
				case row.repo == "":
				case check.Repo == nil:
					t.Errorf("check %s of %s carries no repo, want %s", row.check, row.issue, row.repo)
				case *check.Repo != row.repo:
					t.Errorf("check %s of %s carries repo %s, want %s", row.check, row.issue, *check.Repo, row.repo)
				}
				if row.check == "k1" && !slices.ContainsFunc(check.Results, func(result rulesResult) bool { return result.IssueKey == child }) {
					t.Errorf("the parent's k1 holds %+v, want among them the pass the child %s recorded", check.Results, child)
				}
			})
		}
	}

	t.Run("dispatch results --as-of a cut after the writes reads the parent's k1 with no repo", func(t *testing.T) {
		var now time.Time
		if err := server.database.Pool.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
			t.Fatalf("read the database's time: %v", err)
		}
		run := server.dispatch(t, "results", "--issue", parent, "--as-of", asof.CutAt(now).String(), "--json")
		if run.code != 0 {
			t.Fatalf("dispatch results --as-of exited %d:\n%s", run.code, run.said())
		}
		if check := rulesChecks(t, run.stdout, "checks", "k1"); check.Repo != nil {
			t.Errorf("check k1 of %s carries repo %s at the cut, want it left out", parent, *check.Repo)
		}
	})
}
