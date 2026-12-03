//go:build e2e

package main

// The live proof of INFRA-7388's checks c-pass-control-surface, c-ci-app-surface,
// c-name-map-surface and c-owner-repo-surface: each test starts this checkout's envoy-dispatch on
// a Postgres database and a NATS server of its own, with a GitHub App whose every call goes to a
// loopback GitHub that answers only the requests the test plans for, and drives it with this
// checkout's dispatch command, which bun runs as an agent session on the shared agent token. A
// pull request head reaches the server as the Envoy listener hands it a webhook's event, on NATS,
// and the server's delivery intake writes the head row. Each step is one subtest, named after what
// it checks, so a result names the subtest it ran, and none is skipped: a missing Postgres or bun
// fails the test by name.
//
// From packages/envoy, with DISPATCH_TEST_DATABASE_URL naming a Postgres server:
//
//	go test -tags e2e -count=1 -run '^TestResultsRules' ./cmd/dispatch/

import (
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rulesOwner and rulesName make rulesRepo, the one repository the loopback GitHub serves: the App
// is installed on it as rulesInstallation, and the projects of the CI tests name it as their
// default repository, so their issues resolve to it and its pull requests are attributed to them.
// rulesOwnRepo is the repository an issue of the repository test names as its own, on which the
// App is not installed.
const (
	rulesOwner        = "acme"
	rulesName         = "widgets"
	rulesRepo         = rulesOwner + "/" + rulesName
	rulesInstallation = 77
	rulesOwnRepo      = "acme/gadgets"
)

// rulesSession is the agent session the dispatch command runs as (DISPATCH_SESSION_ID), on the
// shared agent token every test process takes (dispatchTestAgentToken).
const rulesSession = "0195d1a0-7388-7000-8000-0000000073e2"

// The Apps whose check runs the loopback GitHub lists: GitHub Actions, the CI App of a repository
// whose CI checks map names no other, and another App, which an installation with checks:write
// lets write a run of any name.
const (
	rulesActionsApp     = 15368
	rulesActionsAppSlug = "github-actions"
	rulesOtherApp       = 57789
	rulesOtherAppSlug   = "codeql"
)

// rulesNegativeControl is the negative control of every check these tests write, and of the pass
// the dispatch command records with --negative-control.
const rulesNegativeControl = "Broke the check's command and watched its run fail."

// rulesEmptyTree is the id git gives a tree with no entries: the .dispatch/architecture of every
// commit the loopback GitHub serves, which holds no note, so an import reads no note's blob.
const rulesEmptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// rulesGitHub is the loopback GitHub of these tests. It answers rulesRepo, installed for the App
// as rulesInstallation: the installation, its grant and its token; the repository and its branch
// main; at each commit the test gives it, the listing of .dispatch, the listing of
// .dispatch/architecture and the blob of .dispatch/ci-checks.yaml; and the check runs of each
// head the test seeds. It answers the installation lookup of rulesOwnRepo 404, as GitHub answers
// a repository the App is not installed on: the results read of an issue that resolves there asks
// it for that repository's default branch. It also answers the reads the process's background
// loops make at start with the App's own token: the rate reading's list of the App's
// installations, which it answers empty, and the App's identity, which the reading then reads;
// and the webhook redelivery sweep's listing of deliveries, which it answers empty. Any other
// request fails the test (githubtest.Unexpected).
type rulesGitHub struct {
	t  *testing.T
	mu sync.Mutex
	// main is the commit the branch main points at.
	main string
	// checksFiles is the text of .dispatch/ci-checks.yaml at each commit the test gave, by commit.
	checksFiles map[string]string
	// runs is the check runs GitHub lists at each head, by commit, in the order given.
	runs map[string][]map[string]any
}

// rulesObjectID is a git-shaped object id for text: its SHA-1, in hex.
func rulesObjectID(text string) string {
	sum := sha1.Sum([]byte(text))
	return hex.EncodeToString(sum[:])
}

// setMain points main at commit, whose .dispatch/ci-checks.yaml is checksFile.
func (g *rulesGitHub) setMain(commit, checksFile string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.main = commit
	g.checksFiles[commit] = checksFile
}

// setRuns is the check runs GitHub lists at head, in the order given.
func (g *rulesGitHub) setRuns(head string, runs ...map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[head] = runs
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

func (g *rulesGitHub) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	repo := "/repos/" + rulesRepo
	installation := map[string]any{
		"id": rulesInstallation, "app_id": 4242, "app_slug": "results-rules", "account": map[string]any{"login": rulesOwner},
		"permissions": map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read"},
	}
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == "/app/installations":
		_, _ = io.WriteString(w, "[]")
	case r.Method == http.MethodGet && path == "/app":
		_, _ = io.WriteString(w, `{"id":4242,"slug":"results-rules"}`)
	case r.Method == http.MethodGet && path == "/app/hook/deliveries":
		_, _ = io.WriteString(w, "[]")
	case r.Method == http.MethodGet && (path == repo+"/installation" || path == fmt.Sprintf("/app/installations/%d", rulesInstallation)):
		_ = json.NewEncoder(w).Encode(installation)
	case r.Method == http.MethodGet && path == "/repos/"+rulesOwnRepo+"/installation":
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	case r.Method == http.MethodPost && path == fmt.Sprintf("/app/installations/%d/access_tokens", rulesInstallation):
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_results_rules", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	case r.Method == http.MethodGet && path == repo:
		_ = json.NewEncoder(w).Encode(map[string]any{"full_name": rulesRepo, "default_branch": "main"})
	case r.Method == http.MethodGet && path == repo+"/git/ref/heads/main":
		_ = json.NewEncoder(w).Encode(map[string]any{"ref": "refs/heads/main", "object": map[string]any{"sha": g.main}})
	case r.Method == http.MethodGet && path == repo+"/commits/main":
		// Ref asks for the commit alone (Accept: application/vnd.github.sha), which GitHub
		// answers as the bare SHA.
		_, _ = io.WriteString(w, g.main)
	case r.Method == http.MethodGet && strings.HasPrefix(path, repo+"/git/trees/"):
		g.serveTree(w, r, strings.TrimPrefix(path, repo+"/git/trees/"))
	case r.Method == http.MethodGet && strings.HasPrefix(path, repo+"/git/blobs/"):
		g.serveBlob(w, r, strings.TrimPrefix(path, repo+"/git/blobs/"))
	case r.Method == http.MethodGet && strings.HasPrefix(path, repo+"/commits/") && strings.HasSuffix(path, "/check-runs"):
		runs := []map[string]any{}
		if r.URL.Query().Get("page") == "1" {
			runs = append(runs, g.runs[strings.TrimSuffix(strings.TrimPrefix(path, repo+"/commits/"), "/check-runs")]...)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs})
	default:
		githubtest.Unexpected(g.t, w, r)
	}
}

// serveTree answers the listing of one directory at a commit, named as `<commit>:<directory>`:
// .dispatch holds the directory architecture and the file ci-checks.yaml, and
// .dispatch/architecture holds nothing. A commit the test gave no file for is a request it did not
// plan for.
func (g *rulesGitHub) serveTree(w http.ResponseWriter, r *http.Request, named string) {
	commit, directory, _ := strings.Cut(named, ":")
	checksFile, given := g.checksFiles[commit]
	switch {
	case given && directory == ".dispatch":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sha": rulesObjectID(".dispatch of " + commit), "truncated": false,
			"tree": []map[string]any{
				{"path": "architecture", "mode": "040000", "type": "tree", "sha": rulesEmptyTree},
				{"path": "ci-checks.yaml", "mode": "100644", "type": "blob", "sha": rulesObjectID(checksFile), "size": len(checksFile)},
			},
		})
	case given && directory == ".dispatch/architecture":
		_ = json.NewEncoder(w).Encode(map[string]any{"sha": rulesEmptyTree, "truncated": false, "tree": []any{}})
	default:
		githubtest.Unexpected(g.t, w, r)
	}
}

// serveBlob answers the blob of a .dispatch/ci-checks.yaml the test gave, base64 as GitHub
// answers one.
func (g *rulesGitHub) serveBlob(w http.ResponseWriter, r *http.Request, id string) {
	for _, checksFile := range g.checksFiles {
		if rulesObjectID(checksFile) == id {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sha": id, "size": len(checksFile), "encoding": "base64",
				"content": base64.StdEncoding.EncodeToString([]byte(checksFile)),
			})
			return
		}
	}
	githubtest.Unexpected(g.t, w, r)
}

// rulesServer is one envoy-dispatch process of these tests, its database, the loopback GitHub its
// App calls, and what the tests drive it with: a NATS client that publishes as the Envoy listener
// does, and this checkout's dispatch command.
type rulesServer struct {
	process   *dispatchProcess
	database  *store.Store
	github    *rulesGitHub
	publisher *bus.Client
	bun, cli  string
}

// startRulesServer starts this checkout's envoy-dispatch on a Postgres database and a NATS server
// of its own, with a GitHub App whose calls go to a loopback GitHub (rulesGitHub), once it is
// healthy. The architecture import's first pass runs as the process starts
// (DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START), when no project has a source yet, and takes the
// import's lease for that period (architecture.Run), so a jittered pass of the same period does
// not import a source a test saves later.
func startRulesServer(t *testing.T) *rulesServer {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s names no Postgres server: these tests run envoy-dispatch on a database of their own there", storetest.DatabaseURLEnv)
	}
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatalf("bun runs the dispatch command these tests drive the server with: %v", err)
	}
	cli, err := filepath.Abs("../../../envoy-client/bin/dispatch.ts")
	if err != nil {
		t.Fatal(err)
	}
	github := &rulesGitHub{t: t, checksFiles: map[string]string{}, runs: map[string][]map[string]any{}}
	githubURL := githubtest.Server(t, githubtest.Spec{Handle: github.serve})
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	env := githubAppEnv(t, githubURL)
	env["DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START"] = "1"
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, Env: env})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the output of envoy-dispatch:\n%s", process.Output.String())
		}
	})
	process.waitHealthy(t)
	publisher, err := bus.Connect([]string{natsURL})
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	return &rulesServer{process: process, database: database, github: github, publisher: publisher, bun: bun, cli: cli}
}

// rulesCLIRun is one run of the dispatch command: its exit code and what it wrote to each stream.
type rulesCLIRun struct {
	code           int
	stdout, stderr string
}

// said is everything the run wrote, stdout then stderr.
func (r rulesCLIRun) said() string { return strings.TrimSpace(r.stdout + "\n" + r.stderr) }

// dispatch runs this checkout's dispatch command with args against the server, as rulesSession on
// the shared agent token, in a home of its own that keeps no transpiler cache, and logs what it
// said.
func (s *rulesServer) dispatch(t *testing.T, args ...string) rulesCLIRun {
	t.Helper()
	home := t.TempDir()
	cmd := exec.CommandContext(testwait.Context(t), s.bun, append([]string{s.cli}, args...)...)
	cmd.Dir = home
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "TMPDIR=" + home,
		"BUN_RUNTIME_TRANSPILER_CACHE_PATH=0",
		"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=" + rulesSession,
		"DISPATCH_URL=" + s.process.url(""), "DISPATCH_TOKEN=" + dispatchTestAgentToken,
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if cmd.ProcessState == nil {
		t.Fatalf("dispatch %s did not run: %v", strings.Join(args, " "), err)
	}
	run := rulesCLIRun{code: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}
	t.Logf("dispatch %s: exit %d:\n%s", strings.Join(args, " "), run.code, run.said())
	return run
}

// rulesCheck is one check of a results answer as these tests read it: its block id, its repo
// (nil where the answer carries none), its ci member, and its results.
type rulesCheck struct {
	BlockID string         `json:"block_id"`
	Repo    *string        `json:"repo"`
	CI      *model.CheckCI `json:"ci"`
	Results []struct {
		ID              string `json:"id"`
		Verdict         string `json:"verdict"`
		NegativeControl string `json:"negative_control"`
		Actor           struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"actor"`
	} `json:"results"`
}

// rulesChecks decodes the checks of a results answer, body, and answers the one whose block id is
// id, failing the test where it holds none.
func rulesChecks(t *testing.T, body, id string) rulesCheck {
	t.Helper()
	var answer struct {
		Checks []rulesCheck `json:"checks"`
	}
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("decode the results answer: %v:\n%s", err, body)
	}
	for _, check := range answer.Checks {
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
	return rulesChecks(t, run.stdout, id)
}

// storedResults is check id of issue as GET /api/v1/issues/{issue}/results answers the test's
// person, for a step that reads what a write stored.
func (s *rulesServer) storedResults(t *testing.T, issue, id string) rulesCheck {
	t.Helper()
	return rulesChecks(t, string(s.process.call(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", "", http.StatusOK)), id)
}

// rulesJSON is value as the JSON body of a request.
func rulesJSON(t *testing.T, value any) string {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// project creates project key and, where repo is not empty, names repo its default repository.
func (s *rulesServer) project(t *testing.T, key, repo string) {
	t.Helper()
	s.process.createProject(t, key, "Results rules "+key)
	if repo != "" {
		s.process.call(t, http.MethodPut, "/api/v1/projects/"+key+"/default-repository", rulesJSON(t, map[string]string{"repo": repo}), http.StatusOK)
	}
}

// issue creates an issue of project titled title, whose own repository is repo where repo is not
// empty, with verification as its Verification document, and answers its key.
func (s *rulesServer) issue(t *testing.T, project, title, repo, verification string) string {
	t.Helper()
	fields := map[string]any{"project": project, "title": title, "spec": "A spec of " + title + ".\n", "force": true}
	if repo != "" {
		fields["repo"] = repo
	}
	var created struct {
		Key string `json:"key"`
	}
	answer := s.process.call(t, http.MethodPost, "/api/v1/issues", rulesJSON(t, fields), http.StatusCreated)
	if err := json.Unmarshal(answer, &created); err != nil || created.Key == "" {
		t.Fatalf("create issue %q: %v: %s", title, err, answer)
	}
	s.process.call(t, http.MethodPost, "/api/v1/issues/"+created.Key+"/artifacts",
		rulesJSON(t, map[string]string{"name": "verification.md", "content": verification}), http.StatusCreated)
	return created.Key
}

// rulesCheckBlock is check block id with words and attributes, each attribute followed by a
// space, as markdown writes it, naming rulesNegativeControl.
func rulesCheckBlock(id, attributes, words string) string {
	return fmt.Sprintf(":::check{#%s %snegative_control=%q}\n%s\n:::\n\n", id, attributes, rulesNegativeControl, words)
}

// openPullRequest hands the server the event the Envoy listener publishes for a webhook of pull
// request number of rulesRepo, opened at head and titled after issue (publishGitHubEvent), once
// Dispatch's delivery intake holds its durable, and waits for the head row the intake writes from
// it, attributed to issue. Dispatch serves no webhook route of its own: a pull request's head
// reaches it as this event, through NATS.
func (s *rulesServer) openPullRequest(t *testing.T, issue string, number int, head string) {
	t.Helper()
	testwait.Eventually(t, "Dispatch's delivery intake to hold its durable", func() bool {
		info, err := s.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && info.PushBound
	})
	publishGitHubEvent(t, s.publisher, contracts.GithubResourceSubject(rulesOwner, rulesName, "pr", strconv.Itoa(number)), map[string]string{
		"kind": "pr", "action": "opened", "merged": "false", "state": "open", "repo": rulesRepo,
		"number": strconv.Itoa(number), "title": issue + " the results rules e2e run", "body": "",
		"head_ref": "legion/" + strings.ToLower(issue), "head_repo": rulesRepo, "head_sha": head, "base_ref": "main",
		"url": fmt.Sprintf("https://github.com/%s/pull/%d", rulesRepo, number), "updated_at": time.Now().UTC().Format(time.RFC3339),
	})
	testwait.Eventually(t, fmt.Sprintf("the head row of %s#%d at %s, attributed to %s", rulesRepo, number, head, issue), func() bool {
		var stored string
		err := s.database.Pool.QueryRow(t.Context(),
			`select head_sha from pull_request_heads where repo = $1 and number = $2 and issue_key = $3 and state = 'open'`,
			rulesRepo, number, issue).Scan(&stored)
		return err == nil && stored == head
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

// requireDerived fails the test unless check holds id, the result derived from a run or runs at a
// head, with verdict, named after GitHub Actions. A check read at two heads holds the result
// derived at each of them.
func requireDerived(t *testing.T, check rulesCheck, id, verdict string) {
	t.Helper()
	for _, result := range check.Results {
		if result.ID != id {
			continue
		}
		if result.Verdict != verdict || result.Actor.ID != rulesActionsAppSlug {
			t.Errorf("check %s's result %s is a %s by %s %s, want a %s by %s", check.BlockID, id, result.Verdict,
				result.Actor.Kind, result.Actor.ID, verdict, rulesActionsAppSlug)
		}
		return
	}
	t.Errorf("check %s holds %+v, want among them the result %s", check.BlockID, check.Results, id)
}

// The check c-pass-control-surface: dispatch result refuses a role's pass that names no negative
// control, 400 NEGATIVE_CONTROL_REQUIRED, and its dry run is refused the same, while the same call
// with --negative-control is recorded. The issue's project names no repository, so the record
// asks GitHub nothing about the commit (readResultRequest).
func TestResultsRulesRefuseAPassWithNoNegativeControl(t *testing.T) {
	t.Parallel()
	server := startRulesServer(t)
	server.project(t, "RRN", "")
	key := server.issue(t, "RRN", "A pass names its negative control", "",
		rulesCheckBlock("c1", "", "The server builds at the head."))
	const commit = "7388000000000000000000000000000000000001"
	pass := []string{"result", "--issue", key, "--check", "c1", "--role", "tester", "--verdict", "pass", "--commit", commit}
	requireRefused := func(t *testing.T, args ...string) {
		t.Helper()
		run := server.dispatch(t, args...)
		if run.code == 0 || !strings.Contains(run.said(), "NEGATIVE_CONTROL_REQUIRED") {
			t.Errorf("dispatch %s exited %d, want a refusal naming NEGATIVE_CONTROL_REQUIRED:\n%s", strings.Join(args, " "), run.code, run.said())
		}
		if check := server.storedResults(t, key, "c1"); len(check.Results) != 0 {
			t.Errorf("check c1 holds %d results after the refused call, want none", len(check.Results))
		}
	}

	t.Run("dispatch result --verdict pass with no --negative-control is refused NEGATIVE_CONTROL_REQUIRED", func(t *testing.T) {
		requireRefused(t, pass...)
	})

	t.Run("dispatch result --verdict pass with no --negative-control and --dry-run is refused NEGATIVE_CONTROL_REQUIRED", func(t *testing.T) {
		requireRefused(t, slices.Concat(pass, []string{"--dry-run"})...)
	})

	t.Run("dispatch result --verdict pass with --negative-control is recorded", func(t *testing.T) {
		run := server.dispatch(t, slices.Concat(pass, []string{"--negative-control", rulesNegativeControl})...)
		if want := fmt.Sprintf("Recorded pass for check c1 of %s at %s", key, commit); run.code != 0 || !strings.Contains(run.stdout, want) {
			t.Fatalf("dispatch result with --negative-control exited %d, want 0 and %q:\n%s", run.code, want, run.said())
		}
		check := server.storedResults(t, key, "c1")
		if len(check.Results) != 1 || check.Results[0].Verdict != "pass" || check.Results[0].NegativeControl != rulesNegativeControl {
			t.Errorf("check c1 holds %+v, want the one pass, naming the negative control %q", check.Results, rulesNegativeControl)
		}
	})
}

// The check c-ci-app-surface: at a head where the only run named as a check's ci_check is another
// App's, dispatch results reads the check absent, and once GitHub Actions' run of that name is
// there too, though its id is the lower, it reads the pass that run derives.
func TestResultsRulesCountOnlyTheCIAppsRun(t *testing.T) {
	t.Parallel()
	server := startRulesServer(t)
	server.project(t, "RRA", rulesRepo)
	const job = "build / test"
	key := server.issue(t, "RRA", "A check CI proves counts only its CI App's run", "",
		rulesCheckBlock("c-build", fmt.Sprintf("ci_check=%q ", job), "The build job passes at the head."))
	const head = "7388000000000000000000000000000000000021"
	server.openPullRequest(t, key, 21, head)
	otherRun := rulesCheckRun(2102, job, "success", rulesOtherApp, rulesOtherAppSlug)

	t.Run("dispatch results reads the check absent where only another App's run carries its name", func(t *testing.T) {
		server.github.setRuns(head, otherRun)
		check := server.results(t, key, "c-build", "")
		requireCI(t, check, "no_result", "absent", head, "")
		if want := fmt.Sprintf("App %d (%s)", rulesOtherApp, rulesOtherAppSlug); check.CI != nil && !strings.Contains(check.CI.Detail, want) {
			t.Errorf("check c-build's detail %q does not name the run it left out, by %s", check.CI.Detail, want)
		}
		if len(check.Results) != 0 {
			t.Errorf("check c-build holds %d results, want none", len(check.Results))
		}
	})

	t.Run("dispatch results reads the check a pass where GitHub Actions' run carries its name", func(t *testing.T) {
		server.github.setRuns(head, rulesCheckRun(2101, job, "success", rulesActionsApp, rulesActionsAppSlug), otherRun)
		check := server.results(t, key, "c-build", "")
		requireCI(t, check, "pass", "success", head, "ci-run:2101")
		requireDerived(t, check, "ci-run:2101", "pass")
	})
}

// The check c-name-map-surface: CI renamed the job a check's ci_check names and split it in two,
// and the repository's .dispatch/ci-checks.yaml maps the old name to the two new ones. At the new
// head of the issue's pull request, which holds runs of the new names alone, dispatch results reads
// the check absent while the map Dispatch holds names no new job for it; after dispatch
// architecture-sync imports the commit whose file names them, it reads a pass through the map, and
// a fail once one mapped run fails. At the old head of the issue's other pull request, which holds
// the old job's run, it reads that run's verdict. The branch first points at a commit whose file
// names no new job, so an import at any moment before the sync reads that commit and changes no
// step's answer.
func TestResultsRulesResolveARenamedJobThroughTheMap(t *testing.T) {
	t.Parallel()
	server := startRulesServer(t)
	const (
		oldJob  = "test / test"
		unitJob = "go / unit"
		raceJob = "go / race"
		before  = "7388000000000000000000000000000000000c01"
		mapped  = "7388000000000000000000000000000000000c02"
		oldHead = "7388000000000000000000000000000000000031"
		newHead = "7388000000000000000000000000000000000032"
	)
	server.github.setMain(before, "app_id: 15368\n")
	server.project(t, "RRM", rulesRepo)
	server.process.call(t, http.MethodPut, "/api/v1/projects/RRM/architecture-sources/"+rulesRepo, `{"branch":"main"}`, http.StatusOK)
	key := server.issue(t, "RRM", "A renamed job resolves through the map", "",
		rulesCheckBlock("c-test", fmt.Sprintf("ci_check=%q ", oldJob), "The test job passes at the head."))
	server.github.setRuns(oldHead, rulesCheckRun(3101, oldJob, "success", rulesActionsApp, rulesActionsAppSlug))
	server.github.setRuns(newHead, rulesCheckRun(3201, unitJob, "success", rulesActionsApp, rulesActionsAppSlug),
		rulesCheckRun(3202, raceJob, "success", rulesActionsApp, rulesActionsAppSlug))
	server.openPullRequest(t, key, 31, oldHead)
	// The open pull request of the highest number is the one a read that names no commit reads.
	server.openPullRequest(t, key, 32, newHead)

	t.Run("dispatch results reads the renamed job's check absent at the new head while the map names no new job", func(t *testing.T) {
		requireCI(t, server.results(t, key, "c-test", ""), "no_result", "absent", newHead, "")
	})

	t.Run("dispatch architecture-sync imports the commit whose .dispatch/ci-checks.yaml maps the old job to the new ones", func(t *testing.T) {
		server.github.setMain(mapped, fmt.Sprintf("app_id: 15368\nchecks:\n  %s:\n    - %s\n    - %s\n", oldJob, unitJob, raceJob))
		run := server.dispatch(t, "architecture-sync", "--project", "RRM")
		if want := fmt.Sprintf("Synced RRM architecture from %s@main: commit %s", rulesRepo, mapped); run.code != 0 || !strings.Contains(run.stdout, want) {
			t.Fatalf("dispatch architecture-sync exited %d, want 0 and %q:\n%s", run.code, want, run.said())
		}
		imported := server.process.logLines(`msg="dispatch: imported the CI checks map"`, "repo="+rulesRepo, "commit="+mapped)
		t.Logf("the process's lines of the import: %q", imported)
		if len(imported) == 0 {
			t.Errorf("the process logged no line of importing the CI checks map of %s at %s", rulesRepo, mapped)
		}
	})

	t.Run("dispatch results reads the renamed job's check a pass through the map at the new head", func(t *testing.T) {
		check := server.results(t, key, "c-test", "")
		requireCI(t, check, "pass", "success", newHead, "ci-run:3201+3202")
		requireDerived(t, check, "ci-run:3201+3202", "pass")
		if check.CI != nil && check.CI.Run != oldJob {
			t.Errorf("check c-test's ci names the run %q, want the old job %q", check.CI.Run, oldJob)
		}
	})

	t.Run("dispatch results reads the check a fail at the new head when one mapped run fails", func(t *testing.T) {
		server.github.setRuns(newHead, rulesCheckRun(3201, unitJob, "success", rulesActionsApp, rulesActionsAppSlug),
			rulesCheckRun(3202, raceJob, "success", rulesActionsApp, rulesActionsAppSlug),
			rulesCheckRun(3203, raceJob, "failure", rulesActionsApp, rulesActionsAppSlug))
		check := server.results(t, key, "c-test", "")
		requireCI(t, check, "fail", "failure", newHead, "ci-run:3201+3203")
		requireDerived(t, check, "ci-run:3201+3203", "fail")
	})

	t.Run("dispatch results --at the old head reads the old job's run there", func(t *testing.T) {
		check := server.results(t, key, "c-test", oldHead)
		requireCI(t, check, "pass", "success", oldHead, "ci-run:3101")
	})
}

// The check c-owner-repo-surface: dispatch api reads GET /api/v1/issues/{key}/results with repo on
// each check, the repository of the check's issue: the issue's own where it names one that
// differs from its project's default repository, and the project's default for an issue of the
// same project that names none.
func TestResultsRulesNameEachChecksRepository(t *testing.T) {
	t.Parallel()
	server := startRulesServer(t)
	server.project(t, "RRR", rulesRepo)
	verification := rulesCheckBlock("c1", "", "The server builds at the head.") +
		rulesCheckBlock("c2", "", "The page loads at the head.")
	own := server.issue(t, "RRR", "An issue in a repository of its own", rulesOwnRepo, verification)
	inherited := server.issue(t, "RRR", "An issue in its project's repository", "", verification)

	for _, row := range []struct {
		name, issue, repo string
	}{
		{"dispatch api reads repo " + rulesOwnRepo + " on each check of an issue whose own repository differs from its project's default", own, rulesOwnRepo},
		{"dispatch api reads repo " + rulesRepo + " on each check of an issue that takes its project's default", inherited, rulesRepo},
	} {
		t.Run(row.name, func(t *testing.T) {
			run := server.dispatch(t, "api", "--path", "/api/v1/issues/"+row.issue+"/results")
			if run.code != 0 {
				t.Fatalf("dispatch api exited %d:\n%s", run.code, run.said())
			}
			for _, id := range []string{"c1", "c2"} {
				check := rulesChecks(t, run.stdout, id)
				switch {
				case check.Repo == nil:
					t.Errorf("check %s of %s carries no repo, want %s", id, row.issue, row.repo)
				case *check.Repo != row.repo:
					t.Errorf("check %s of %s carries repo %s, want %s", id, row.issue, *check.Repo, row.repo)
				default:
					t.Logf("check %s of %s carries repo %s", id, row.issue, *check.Repo)
				}
			}
		})
	}
}
