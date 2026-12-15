//go:build e2e

package main

// The live proof that a results read sends GitHub no request of its own but the check-run read:
// the real envoy-dispatch, on a Postgres database of its own and with a local NATS server, holds a
// throwaway GitHub App whose every call goes to a GitHub stand-in that records each request
// (DISPATCH_GITHUB_API_BASE), and the dispatch command (packages/envoy-client/bin/dispatch.ts, run
// with bun) reads each state of the spec's first requirement with `dispatch results --issue`. The
// stand-in answers the reads with GitHub's own answers, captured from a public repository into
// testdata/results-reads, whose README names each capture's command; the test renames the
// repository and names the issue in Go, and never edits a captured file.
//
// Every window the test counts holds the requests of the one thing it waits for. The test's own
// session holds the lease of each loop that reads GitHub from before the process starts, so each of
// those loops skips its pass (duty.Exclusive). The rate reading, the one loop that takes no lease,
// sends its first pass before the first window opens, and the test waits for that pass's line. The
// delivery reconcile is then let make exactly one pass: the stand-in holds that pass's first GitHub
// request while the test's session queues for the lease behind the pass, so the queued session
// takes the lease the moment the pass gives it back, before the loop's next tick can try for it.

import (
	"bytes"
	"context"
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
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// resultsReadsBinEnv names a prebuilt envoy-dispatch the driver runs in place of this tree's own
// build (cmdtest.Build, where it is empty). The negative control names the base commit's build:
// its first read of the state whose result commit has no stored pull request sends GitHub that
// commit's pull request read, and the state's subtest fails naming it.
const resultsReadsBinEnv = "RESULTS_READS_E2E_DISPATCH_BIN"

// resultsReadsSession is the agent session the dispatch command runs as (DISPATCH_SESSION_ID).
const resultsReadsSession = "0195d1a0-7389-7000-8000-00000000e2e1"

// What the captures are of (testdata/results-reads/README.md): the public repository every
// captured answer names, the check run of the captured listing that the check CI proves names in
// its ci_check, and the pull request whose head the check runs were listed at.
const (
	resultsReadsCapturedRepo = "cybermonklabs/legion"
	resultsReadsCIRun        = "ci-ok"
	resultsReadsRunsPull     = 7136
)

// resultsReadsInstallation is the App installation the stand-in puts every seeded repository in,
// and resultsReadsTokenMint the path its token is minted at.
const resultsReadsInstallation = 1

var resultsReadsTokenMint = fmt.Sprintf("/app/installations/%d/access_tokens", resultsReadsInstallation)

// resultsReadsDrainLease is the delivery reconcile's lease (delivery's deliveryReconcileLease),
// under which a pass reads the owed comparison reads. resultsReadsLoopLeases are it and the leases
// of the other loops that read GitHub with the App the process holds: the webhook redelivery
// sweep's (redeliver's webhookRedeliveryLease), the CI reconcile's and its verify loop's, and the
// architecture import's (architecture's architectureImportLease). The merge window's two loops run
// only where DISPATCH_MERGE_WINDOW_REPOS names a repository, and this process names none.
const resultsReadsDrainLease = "delivery-reconcile"

var resultsReadsLoopLeases = []string{
	resultsReadsDrainLease, "webhook-redelivery", cireconcile.Lease, cireconcile.VerifyLease, "architecture-import",
}

// resultsReadsUnlockLeases gives back each lease $2 names, each of which the session holds once.
const resultsReadsUnlockLeases = `select bool_and(pg_advisory_unlock($1, hashtext(n))) from unnest($2::text[]) n`

// The Verification documents' checks, as the API package's parity rows write them: a check of
// each `when`, and a check CI proves through the captured run resultsReadsCIRun.
const (
	resultsReadsBeforeMerge   = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe server records a result against a check.\n:::\n"
	resultsReadsAfterMerge    = ":::check{#m1 when=\"after_merge\"}\nThe branch the work merged into carries the commit.\n:::\n"
	resultsReadsDefaultBranch = ":::check{#d1 when=\"default_branch\"}\nThe trunk carries the commit.\n:::\n"
	resultsReadsCIProves      = ":::check{#c1 negative_control=\"Break the build and watch the run fail.\" ci_check=\"" +
		resultsReadsCIRun + "\"}\nThe server builds at the head.\n:::\n"
)

// TestResultsReadsSendNoGitHubRequest seeds each state of R1 of the results read's spec on an issue
// of its own, in a repository of its own, and reads it with `dispatch results --issue <key>
// --json`: an open head with a check CI proves, a merged head, a result commit with no stored pull
// request, a linked pull request with no stored head, a repository with no stored default branch, a
// commit with no stored branch answer, a commit and merge pair with no stored hold answer, and a
// merged pull request with no stored merge time or merge commit. Each read sends GitHub no request
// but the check-run read and the installation token it needs, answers where the result stands as
// the stored rows leave it (unknown for read_failed where the answer it needs is missing), and
// leaves one owed read for each missing answer, held for its issue as missing. Each subtest fails
// naming every other request its read sent; once any has failed, the test stops there and waits
// for no pass.
//
// The delivery reconcile then makes one pass, which sends GitHub one read for each owed key, beside
// only the installation and token setup those reads need, stores each answer, deletes every owed
// row, records its attempt in github_read_attempts and logs one line of the owed reads. A second
// read of each state, after the pass, sends GitHub no comparison request either, answers from the
// stored row, owes nothing, and finds the issue woken once for each read it owed
// (issue.github_read_landed, with the read's kind and repository).
func TestResultsReadsSendNoGitHubRequest(t *testing.T) {
	capture := loadResultsReadsCapture(t)
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	github := newResultsReadsGitHub(t)
	// Before the process starts, so no pass of a loop that reads GitHub runs before the test
	// counts.
	leases := holdResultsReadsLeases(t, database)

	env := githubAppEnv(t, github.url)
	env["DISPATCH_TEST_HOOKS"] = "1"
	env["DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL"] = "2s"
	binary := os.Getenv(resultsReadsBinEnv)
	if binary == "" {
		t.Log("envoy-dispatch: this tree's build")
	} else {
		t.Logf("envoy-dispatch: %s (%s)", binary, resultsReadsBinEnv)
	}
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: natsURL, Binary: binary, Env: env,
	})
	process.waitHealthy(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s\n%s", dispatchOutputHeading, process.Output.String())
		}
	})

	// The rate reading takes no lease: it reads at once, lists the App's installations, which the
	// stand-in answers with none, reads the App itself for its id and slug, and logs its line, and
	// its next pass is ten minutes away (githubrate.Interval). Every request before its line is the
	// start's, and nothing else of the process may have sent one.
	reading := serverReading(t, process, "the GitHub rate reading's first pass, the one loop that reads GitHub with no lease",
		func(map[string]any) bool { return true })
	started := github.since(0)
	t.Logf("github requests: the process's start sent %s; the rate reading logged %v", resultsReadsRoutes(started), reading)
	if !slices.ContainsFunc(started, func(request resultsReadsRequest) bool { return request.route() == "GET /app/installations" }) {
		t.Fatalf("the rate reading logged its line with no GET /app/installations before it: %s", resultsReadsRoutes(started))
	}
	for _, request := range started {
		if route := request.route(); route != "GET /app/installations" && route != "GET /app" {
			t.Errorf("the process sent GitHub %s as it started; with every loop's lease held only the rate reading reads GitHub then, and it sends GET /app/installations and GET /app", request)
		}
	}

	cli, err := filepath.Abs("../../../envoy-client/bin/dispatch.ts")
	if err != nil {
		t.Fatal(err)
	}
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatalf("bun runs the dispatch command: %v", err)
	}
	rig := &resultsReadsRig{
		ctx: testwait.Context(t), capture: capture, database: database, process: process, github: github,
		leases: leases, cli: cli, bun: bun,
	}

	states := resultsReadsStates(capture)
	seeded := make([]resultsReadsSeeded, len(states))
	for i, state := range states {
		t.Run(state.name, func(t *testing.T) {
			seeded[i] = rig.seed(t, state)
			answer := rig.read(t, state, seeded[i].issue, "first")
			rig.requireStands(t, state, answer, seeded[i].result, "first", state.before, state.beforeCompared)
			rig.requireOwed(t, fmt.Sprintf("state %q, the first read,", state.name), seeded[i].issue, state.owed...)
		})
	}
	if t.Failed() {
		t.Fatal("a first read above failed, so the test waits for no delivery reconcile pass")
	}

	rig.onePass(t, states, seeded)

	for i, state := range states {
		t.Run(state.name+", read again after the pass", func(t *testing.T) {
			issue := seeded[i].issue
			answer := rig.read(t, state, issue, "after the pass")
			rig.requireStands(t, state, answer, seeded[i].result, "after the pass", state.after, state.afterCompared)
			rig.requireOwed(t, fmt.Sprintf("state %q, the read after the pass,", state.name), issue)
			want := []string{}
			for _, owed := range state.owed {
				want = append(want, fmt.Sprintf("kind %s, repo %s", owed.kind, owed.repo))
			}
			if got := rig.landed(t, issue); !slices.Equal(got, want) {
				t.Errorf("state %q: after the pass %s holds the %s events %v, want %v", state.name, issue, delivery.GitHubReadLandedEventType, got, want)
			}
		})
	}
}

// resultsReadsCapture is the five captured answers and what the states read off them.
type resultsReadsCapture struct {
	repository, checkRuns, pull, commitPulls, compare []byte
	// number, head and merge are the captured merged pull request's number, final head and merge
	// commit, mergedAt and updatedAt when it merged and when GitHub last updated it, title its
	// title and headRef its branch.
	number              int
	head, merge         string
	mergedAt, updatedAt time.Time
	title, headRef      string
	// branch is the repository's default branch, and trunk the commit it stood at when the
	// compare of the branch with merge was read, which says that trunk's history holds merge.
	branch, trunk string
	// runsHead is the commit the check runs were listed at, and ciRunID the id of the run named
	// resultsReadsCIRun among them.
	runsHead string
	ciRunID  int64
}

// loadResultsReadsCapture reads testdata/results-reads and fails the test unless the captures are
// what the states take them to be: a merged pull request of resultsReadsCapturedRepo from a branch
// of its own into its default branch, the list GitHub names for its head holding it alone, a
// compare saying the default branch holds its merge commit, and check runs of one commit among
// which resultsReadsCIRun passed.
func loadResultsReadsCapture(t *testing.T) resultsReadsCapture {
	t.Helper()
	read := func(name string) []byte {
		body, err := os.ReadFile(filepath.Join("testdata", "results-reads", name))
		if err != nil {
			t.Fatalf("read the captured %s: %v", name, err)
		}
		return body
	}
	decode := func(name string, body []byte, into any) {
		if err := json.Unmarshal(body, into); err != nil {
			t.Fatalf("decode the captured %s: %v", name, err)
		}
	}
	c := resultsReadsCapture{
		repository: read("repository.json"), checkRuns: read("check-runs.json"), pull: read("pull-request.json"),
		commitPulls: read("commit-pulls.json"), compare: read("compare.json"),
	}

	var repository struct {
		FullName      string `json:"full_name"`
		DefaultBranch string `json:"default_branch"`
	}
	decode("repository.json", c.repository, &repository)
	if repository.FullName != resultsReadsCapturedRepo || repository.DefaultBranch == "" {
		t.Fatalf("the captured repository is %q with the default branch %q, want %s with one", repository.FullName, repository.DefaultBranch, resultsReadsCapturedRepo)
	}
	c.branch = repository.DefaultBranch

	type repositoryRef struct {
		FullName string `json:"full_name"`
	}
	type pullRequest struct {
		Number         int        `json:"number"`
		Title          string     `json:"title"`
		State          string     `json:"state"`
		MergedAt       *time.Time `json:"merged_at"`
		UpdatedAt      time.Time  `json:"updated_at"`
		MergeCommitSHA string     `json:"merge_commit_sha"`
		Head           struct {
			Ref  string        `json:"ref"`
			SHA  string        `json:"sha"`
			Repo repositoryRef `json:"repo"`
		} `json:"head"`
		Base struct {
			Ref  string        `json:"ref"`
			Repo repositoryRef `json:"repo"`
		} `json:"base"`
	}
	var pull pullRequest
	decode("pull-request.json", c.pull, &pull)
	if pull.State != "closed" || pull.MergedAt == nil || pull.MergeCommitSHA == "" || pull.Head.SHA == "" ||
		pull.Head.Repo.FullName != resultsReadsCapturedRepo || pull.Base.Repo.FullName != resultsReadsCapturedRepo || pull.Base.Ref != c.branch {
		t.Fatalf("the captured pull request is not one of %s merged from a branch of its own into %s: %+v", resultsReadsCapturedRepo, c.branch, pull)
	}
	c.number, c.head, c.merge = pull.Number, pull.Head.SHA, pull.MergeCommitSHA
	c.mergedAt, c.updatedAt, c.title, c.headRef = *pull.MergedAt, pull.UpdatedAt, pull.Title, pull.Head.Ref

	var listed []pullRequest
	decode("commit-pulls.json", c.commitPulls, &listed)
	if len(listed) != 1 || listed[0].Number != c.number || listed[0].Head.SHA != c.head || listed[0].MergeCommitSHA != c.merge {
		t.Fatalf("the captured pull requests of %.7s are %+v, want pull request %d alone", c.head, listed, c.number)
	}

	var compare struct {
		Status     string `json:"status"`
		BaseCommit struct {
			SHA string `json:"sha"`
		} `json:"base_commit"`
		MergeBaseCommit struct {
			SHA string `json:"sha"`
		} `json:"merge_base_commit"`
	}
	decode("compare.json", c.compare, &compare)
	if compare.Status != "behind" || compare.MergeBaseCommit.SHA != c.merge || compare.BaseCommit.SHA == "" {
		t.Fatalf("the captured compare of %s with %.7s answers %q, merge base %.7s, base %.7s; want behind, with the merge commit as the merge base",
			c.branch, c.merge, compare.Status, compare.MergeBaseCommit.SHA, compare.BaseCommit.SHA)
	}
	c.trunk = compare.BaseCommit.SHA

	var runs struct {
		CheckRuns []struct {
			ID         int64  `json:"id"`
			Name       string `json:"name"`
			HeadSHA    string `json:"head_sha"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
		} `json:"check_runs"`
	}
	decode("check-runs.json", c.checkRuns, &runs)
	for _, run := range runs.CheckRuns {
		if c.runsHead == "" {
			c.runsHead = run.HeadSHA
		}
		if run.HeadSHA != c.runsHead {
			t.Fatalf("the captured check runs are of %.7s and %.7s, want one commit's", c.runsHead, run.HeadSHA)
		}
		if run.Name == resultsReadsCIRun && run.Status == "completed" && run.Conclusion == "success" {
			c.ciRunID = run.ID
		}
	}
	if c.runsHead == "" || c.ciRunID == 0 {
		t.Fatalf("the captured check runs hold no completed %s that passed", resultsReadsCIRun)
	}
	return c
}

// resultsReadsRequest is one request the stand-in GitHub took.
type resultsReadsRequest struct {
	method, path, query string
}

// route is the request's method and path, which the windows are counted by.
func (r resultsReadsRequest) route() string { return r.method + " " + r.path }

func (r resultsReadsRequest) String() string {
	if r.query == "" {
		return r.route()
	}
	return r.route() + "?" + r.query
}

// resultsReadsRoutes is requests on one line, each route with its count, in the order each was
// first sent, or none.
func resultsReadsRoutes(requests []resultsReadsRequest) string {
	if len(requests) == 0 {
		return "none"
	}
	counts := map[string]int{}
	var order []string
	for _, request := range requests {
		route := request.route()
		if counts[route] == 0 {
			order = append(order, route)
		}
		counts[route]++
	}
	sent := make([]string, 0, len(order))
	for _, route := range order {
		sent = append(sent, fmt.Sprintf("%s=%d", route, counts[route]))
	}
	return strings.Join(sent, " ")
}

// resultsReadsRepo is what the stand-in GitHub answers about one repository. A request it holds no
// answer for fails the test (githubtest.Unexpected).
type resultsReadsRepo struct {
	// repository answers GET /repos/{owner}/{repo}.
	repository []byte
	// holds is the commits GET /repos/{owner}/{repo}/commits/{sha} answers as the repository's;
	// every other commit gets GitHub's 422 for a commit it does not hold.
	holds []string
	// pulls is what GitHub names for a commit (GET /repos/{owner}/{repo}/commits/{sha}/pulls)
	// once the stand-in names pull requests (resultsReadsGitHub.namePulls). Before that, as when
	// the result was recorded, GitHub fails to list them, so the record's read stores no answered
	// read of the commit; for every other commit it names none.
	pulls map[string][]byte
	// pull answers GET /repos/{owner}/{repo}/pulls/{number}, by number.
	pull map[int][]byte
	// runs answers the first page of GET /repos/{owner}/{repo}/commits/{sha}/check-runs, by commit.
	runs map[string][]byte
	// compare answers GET /repos/{owner}/{repo}/compare/{base}...{head}, by base...head.
	compare map[string][]byte
}

// resultsReadsGitHub is the stand-in GitHub: it records every request it takes, in order, before
// it answers it (githubtest.Spec.Record), so a window is the requests between two marks, and it can
// hold the first request after arm until open, which is how the test learns that a pass holds the
// delivery reconcile's lease.
type resultsReadsGitHub struct {
	t   *testing.T
	url string

	mu       sync.Mutex
	requests []resultsReadsRequest
	repos    map[string]*resultsReadsRepo

	named   atomic.Bool
	armed   atomic.Bool
	arrived chan string
	release chan struct{}
	opened  sync.Once
}

func newResultsReadsGitHub(t *testing.T) *resultsReadsGitHub {
	t.Helper()
	g := &resultsReadsGitHub{
		t: t, repos: map[string]*resultsReadsRepo{}, arrived: make(chan string, 1), release: make(chan struct{}),
	}
	g.url = githubtest.Server(t, githubtest.Spec{Record: g.record, Handle: g.serve})
	// Before the server's close, which waits for every request: a request the gate still holds
	// when the test ends is let go.
	t.Cleanup(g.open)
	return g
}

func (g *resultsReadsGitHub) record(r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requests = append(g.requests, resultsReadsRequest{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery})
}

// mark is where the next window starts.
func (g *resultsReadsGitHub) mark() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.requests)
}

// since is every request taken from mark on.
func (g *resultsReadsGitHub) since(mark int) []resultsReadsRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests[mark:])
}

// add makes the stand-in answer repo as answers says, from now on.
func (g *resultsReadsGitHub) add(repo string, answers *resultsReadsRepo) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.repos[repo] = answers
}

func (g *resultsReadsGitHub) repo(name string) *resultsReadsRepo {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.repos[name]
}

// namePulls makes GitHub name, from now on, the pull requests each repository's pulls holds.
func (g *resultsReadsGitHub) namePulls() { g.named.Store(true) }

// arm makes the stand-in hold the next request it takes, after sending its route on arrived, until
// open.
func (g *resultsReadsGitHub) arm() { g.armed.Store(true) }

// open lets the held request go, and every later one, once.
func (g *resultsReadsGitHub) open() { g.opened.Do(func() { close(g.release) }) }

func (g *resultsReadsGitHub) serve(w http.ResponseWriter, r *http.Request) {
	if g.armed.CompareAndSwap(true, false) {
		g.arrived <- r.Method + " " + r.URL.Path
		<-g.release
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
		// The rate reading's list: no installation, so its pass reads no counter.
		_, _ = io.WriteString(w, "[]")
		return
	case r.Method == http.MethodGet && r.URL.Path == "/app":
		_, _ = io.WriteString(w, `{"id":4242,"slug":"multiprocess","name":"Results reads"}`)
		return
	case r.Method == http.MethodPost && r.URL.Path == resultsReadsTokenMint:
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_results_reads","expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		return
	}
	path, isRepository := strings.CutPrefix(r.URL.Path, "/repos/")
	parts := strings.Split(path, "/")
	if !isRepository || r.Method != http.MethodGet || len(parts) < 2 {
		githubtest.Unexpected(g.t, w, r)
		return
	}
	answers, rest := g.repo(parts[0]+"/"+parts[1]), parts[2:]
	if answers == nil {
		githubtest.Unexpected(g.t, w, r)
		return
	}
	status, body := http.StatusOK, []byte(nil)
	switch {
	case len(rest) == 0:
		body = answers.repository
	case len(rest) == 1 && rest[0] == "installation":
		body = fmt.Appendf(nil, `{"id":%d,"app_slug":"multiprocess","permissions":{"checks":"read","contents":"read","pull_requests":"read"}}`,
			resultsReadsInstallation)
	case len(rest) == 2 && rest[0] == "commits":
		body = fmt.Appendf(nil, `{"sha":%q}`, rest[1])
		if !slices.Contains(answers.holds, rest[1]) {
			status, body = http.StatusUnprocessableEntity, fmt.Appendf(nil, `{"message":"No commit found for SHA: %s","status":"422"}`, rest[1])
		}
	case len(rest) == 3 && rest[0] == "commits" && rest[2] == "pulls":
		named := answers.pulls[rest[1]]
		switch {
		case named != nil && g.named.Load():
			body = named
		case named != nil:
			status, body = http.StatusInternalServerError, []byte(`{"message":"Server Error"}`)
		default:
			body = []byte("[]")
		}
	case len(rest) == 3 && rest[0] == "commits" && rest[2] == "check-runs":
		body = answers.runs[rest[1]]
		if page := r.URL.Query().Get("page"); body != nil && page != "" && page != "1" {
			body = []byte(`{"total_count":0,"check_runs":[]}`)
		}
	case len(rest) == 3 && rest[0] == "pulls" && rest[2] == "commits":
		// A pull request's commits carry no trailer here, so its attribution rests on its title.
		body = []byte("[]")
	case len(rest) == 2 && rest[0] == "pulls":
		if number, err := strconv.Atoi(rest[1]); err == nil {
			body = answers.pull[number]
		}
	case len(rest) == 2 && rest[0] == "compare":
		body = answers.compare[rest[1]]
	}
	if body == nil {
		githubtest.Unexpected(g.t, w, r)
		return
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// resultsReadsAnswerOf is a captured answer as GitHub would give it about repo: every string of it
// that names the captured repository names repo instead, and edit, where it is not nil, then
// changes the decoded answer. Numbers keep their captured text (json.Decoder.UseNumber).
func resultsReadsAnswerOf(t *testing.T, captured []byte, repo string, edit func(any)) []byte {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(captured))
	decoder.UseNumber()
	var answer any
	if err := decoder.Decode(&answer); err != nil {
		t.Fatalf("decode a captured answer: %v", err)
	}
	answer = resultsReadsRenamed(answer, repo)
	if edit != nil {
		edit(answer)
	}
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatalf("encode a captured answer about %s: %v", repo, err)
	}
	return encoded
}

// resultsReadsRenamed is value with resultsReadsCapturedRepo replaced by repo in each of its
// strings.
func resultsReadsRenamed(value any, repo string) any {
	switch v := value.(type) {
	case string:
		return strings.ReplaceAll(v, resultsReadsCapturedRepo, repo)
	case map[string]any:
		for key, field := range v {
			v[key] = resultsReadsRenamed(field, repo)
		}
	case []any:
		for i, item := range v {
			v[i] = resultsReadsRenamed(item, repo)
		}
	}
	return value
}

// resultsReadsPullAnswer is the captured pull request, or the captured list naming it, as GitHub
// would answer it about repo for issue: its title starts with the issue's key, so the attribution
// credits it from the title and reads none of its commits, and where open, it is open, as it was
// before it merged.
func resultsReadsPullAnswer(t *testing.T, captured []byte, repo, issue string, open bool) []byte {
	t.Helper()
	return resultsReadsAnswerOf(t, captured, repo, func(answer any) {
		pulls := []any{answer}
		if list, isList := answer.([]any); isList {
			pulls = list
		}
		for _, item := range pulls {
			pull, isObject := item.(map[string]any)
			title, hasTitle := pull["title"].(string)
			if !isObject || !hasTitle {
				t.Fatalf("a captured pull request answer holds %v, which is no pull request", item)
			}
			pull["title"] = issue + ": " + title
			if !open {
				continue
			}
			pull["state"], pull["merged_at"], pull["closed_at"] = "open", nil, nil
			if _, held := pull["merged"]; held {
				pull["merged"] = false
			}
			if _, held := pull["merged_by"]; held {
				pull["merged_by"] = nil
			}
		}
	})
}

// resultsReadsLeases is the test's one session of the process's database. From before the process
// starts it holds the leases of the loops that read GitHub (resultsReadsLoopLeases), each as duty's
// takeLease takes it, the two-key advisory lock of duty's namespace and the lease's name, so every
// pass of those loops skips while the test counts a window (duty.Exclusive).
type resultsReadsLeases struct {
	conn *pgxpool.Conn
	pid  int32
	held []string
	// waiter is the end of a take of the lease waiting names that queues behind its holder
	// (queue), nil while none runs, and stop ends that take.
	waiter  <-chan error
	waiting string
	stop    context.CancelFunc
}

// holdResultsReadsLeases takes every lease of resultsReadsLoopLeases on one connection of database
// held for the whole test, and gives back whatever it holds when the test ends
// (duty.FreeSessionLock, which closes rather than returns a connection whose unlock failed).
func holdResultsReadsLeases(t *testing.T, database *store.Store) *resultsReadsLeases {
	t.Helper()
	ctx := testwait.Context(t)
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the connection that holds the loops' leases: %v", err)
	}
	leases := &resultsReadsLeases{conn: conn}
	t.Cleanup(func() { leases.giveBack(t) })
	if err := conn.QueryRow(ctx, `select pg_backend_pid()`).Scan(&leases.pid); err != nil {
		t.Fatalf("read the backend of the session that holds the loops' leases: %v", err)
	}
	for _, name := range resultsReadsLoopLeases {
		var taken bool
		if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1, hashtext($2))`, blockIndexLeaseNamespace, name).Scan(&taken); err != nil {
			t.Fatalf("take the %q lease: %v", name, err)
		}
		if !taken {
			t.Fatalf("another session holds the %q lease of a database no process serves yet", name)
		}
		leases.held = append(leases.held, name)
	}
	return leases
}

// free gives name's lease back, so the loop's next tick takes it.
func (l *resultsReadsLeases) free(t *testing.T, ctx context.Context, name string) {
	t.Helper()
	var freed bool
	if err := l.conn.QueryRow(ctx, `select pg_advisory_unlock($1, hashtext($2))`, blockIndexLeaseNamespace, name).Scan(&freed); err != nil || !freed {
		t.Fatalf("give the %q lease back: freed %t, %v", name, freed, err)
	}
	l.held = slices.DeleteFunc(l.held, func(held string) bool { return held == name })
}

// queue starts a take of name's lease that waits behind its holder (pg_advisory_lock, where duty's
// takeLease answers false at once) on the session, from a goroutine of its own, and answers the
// channel its end is sent on.
func (l *resultsReadsLeases) queue(name string) <-chan error {
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	l.waiter, l.waiting, l.stop = done, name, stop
	go func() {
		_, err := l.conn.Exec(ctx, `select pg_advisory_lock($1, hashtext($2))`, blockIndexLeaseNamespace, name)
		done <- err
	}()
	return done
}

// ended takes the end of the queued take, err: the session holds the lease again where err is nil.
func (l *resultsReadsLeases) ended(err error) {
	l.stop()
	if err == nil {
		l.held = append(l.held, l.waiting)
	}
	l.waiter, l.waiting, l.stop = nil, "", nil
}

// awaitQueued waits until the queued take of the lease waits behind another backend, as pg_locks
// and pg_blocking_pids read the queue (lockwaittest), and answers the backends it waits behind. A
// take that ended first took a lease no pass held, which fails the test, naming request, the
// request the stand-in holds.
func (l *resultsReadsLeases) awaitQueued(t *testing.T, ctx context.Context, database *store.Store, request string) []int32 {
	t.Helper()
	name := l.waiting
	return testwait.Until(t, fmt.Sprintf("the test's take of the %q lease to queue behind the pass that holds it", name), func() ([]int32, bool) {
		select {
		case err := <-l.waiter:
			l.ended(err)
			t.Fatalf("the test's take of the %q lease ended (%v) before it queued: no pass held the lease while the stand-in held %s", name, err, request)
		default:
		}
		var blockers []int32
		var waits bool
		if err := database.Pool.QueryRow(ctx, `
			select coalesce((select array_agg(b order by b) from unnest(pg_blocking_pids($1)) b), '{}'),
				exists (select 1 from pg_stat_activity where pid = $1 and `+lockwaittest.WaitingOn("advisory")+`)
		`, l.pid).Scan(&blockers, &waits); err != nil {
			t.Fatalf("read whether the test's take of the %q lease waits: %v", name, err)
		}
		return blockers, waits && len(blockers) > 0
	})
}

// giveBack ends a queued take still running, then gives back every lease the session holds. Where
// the test has failed already, a failure to give them back is logged rather than reported again.
func (l *resultsReadsLeases) giveBack(t *testing.T) {
	if l.waiter != nil {
		l.stop()
		l.ended(testwait.Receive(t, "the test's queued take of a lease to end", l.waiter))
	}
	if len(l.held) == 0 {
		l.conn.Release()
		return
	}
	if err := duty.FreeSessionLock(l.conn, resultsReadsUnlockLeases, blockIndexLeaseNamespace, l.held); err != nil {
		if t.Failed() {
			t.Logf("give back the leases %v: %v", l.held, err)
			return
		}
		t.Errorf("give back the leases %v: %v", l.held, err)
	}
}

// resultsReadsOwed is one row of comparison_reads_owed: the read it owes, by its key, the issues
// that owe it and those among them whose read found the answer missing.
type resultsReadsOwed struct {
	kind, repo, ref, sha string
	number               int
	issues, missing      []string
}

func (o resultsReadsOwed) key() string {
	return fmt.Sprintf("%s of %s (ref %q, sha %q, number %d)", o.kind, o.repo, o.ref, o.sha, o.number)
}

func (o resultsReadsOwed) String() string {
	return fmt.Sprintf("%s owed by %v, missing for %v", o.key(), o.issues, o.missing)
}

// route is the one read of GitHub the delivery reconcile makes for the owed row (readOwed): the
// pull requests of a commit, the repository's default branch, the compare of a branch with a
// commit, the compare of a commit with a merge it may hold, or the pull request.
func (o resultsReadsOwed) route() string {
	switch o.kind {
	case string(delivery.OwedCommitPulls):
		return "GET /repos/" + o.repo + "/commits/" + o.sha + "/pulls"
	case string(delivery.OwedDefaultBranch):
		return "GET /repos/" + o.repo
	case string(delivery.OwedCommitOnBranch):
		return "GET /repos/" + o.repo + "/compare/" + o.ref + "..." + o.sha
	case string(delivery.OwedCommitHolds):
		return "GET /repos/" + o.repo + "/compare/" + o.sha + "..." + o.ref
	case string(delivery.OwedMergedPullRequest):
		return fmt.Sprintf("GET /repos/%s/pulls/%d", o.repo, o.number)
	}
	return "no read of kind " + o.kind
}

// resultsReadsState is one state of R1: the issue, its repository and the result whose commit the
// state is about; what the stand-in answers and the rows stored before the result is recorded; the
// reads the first read owes; and where the result stands at the first read and at the read after
// the pass, with what its check compared with ("" where the row asks nothing of it).
type resultsReadsState struct {
	name, project, repo string
	// linked is the repository of the pull request the issue links, "" where it links none.
	linked       string
	verification string
	check        string
	commit       string
	github       func(t *testing.T, issue string) map[string]*resultsReadsRepo
	seed         func(t *testing.T, rig *resultsReadsRig, issue string)
	owed         []resultsReadsOwed
	// ci says the issue's Verification document holds the check CI proves, c1, whose read at the
	// open head is the one request the read sends GitHub.
	ci                     bool
	before, beforeCompared string
	after, afterCompared   string
	// linkedNumber is the number of the pull request of linked the issue links.
	linkedNumber int
}

// repos is the repositories the state's read may read the check runs of.
func (s resultsReadsState) repos() []string {
	if s.linked == "" {
		return []string{s.repo}
	}
	return []string{s.repo, s.linked}
}

// resultsReadsStates is the eight states of R1, each in a repository of its own, mirroring the
// rows of the API package's TestAResultsReadSendsGitHubNoRequestButTheCheckRunRead and
// TestAMissWakesTheIssueOnceTheBackgroundReadLands with the captured commits: the merged pull
// request's final head and merge commit, the default branch's head that holds that merge, and the
// commit the check runs were listed at.
func resultsReadsStates(c resultsReadsCapture) []resultsReadsState {
	const (
		openHead        = "example/reads-open-head"
		mergedHead      = "example/reads-merged-head"
		noPull          = "example/reads-no-pull"
		linkedOwn       = "example/reads-linked-own"
		linkedTools     = "example/reads-linked-tools"
		noDefaultBranch = "example/reads-no-default-branch"
		noBranchAnswer  = "example/reads-no-branch-answer"
		noHoldAnswer    = "example/reads-no-hold-answer"
		mergeUnknown    = "example/reads-merge-unknown"
		// ownNumber is the open pull request of linkedOwn the linked state stores.
		ownNumber = 1
	)
	unknown := model.CommitUnknown + " (" + model.ReasonReadFailed + ")"
	atBranch := model.CommitAtBasis + " branch " + c.branch
	atMerge := atBranch + fmt.Sprintf(" holding merge %.7s", c.merge)
	open := fmt.Sprintf("pull request %d at %.7s", resultsReadsRunsPull, c.runsHead)
	merged := fmt.Sprintf("pull request %d at %.7s, merged", c.number, c.head)
	branch := "branch " + c.branch
	held := fmt.Sprintf("branch %s holding merge %.7s", c.branch, c.merge)
	repository := func(t *testing.T, repo string) []byte { return resultsReadsAnswerOf(t, c.repository, repo, nil) }
	mergedRow := func(repo, issue string) resultsReadsHead {
		return resultsReadsHead{repo: repo, number: c.number, sha: c.head, issue: issue, state: "merged",
			mergedAt: &c.mergedAt, merge: c.merge, eventAt: &c.updatedAt}
	}
	return []resultsReadsState{
		{
			name: "1 an open head with a check CI proves", project: "RRA", repo: openHead,
			verification: resultsReadsCIProves + "\n" + resultsReadsBeforeMerge, check: "k1", commit: c.runsHead, ci: true,
			github: func(t *testing.T, _ string) map[string]*resultsReadsRepo {
				return map[string]*resultsReadsRepo{openHead: {
					repository: repository(t, openHead), holds: []string{c.runsHead},
					runs: map[string][]byte{c.runsHead: resultsReadsAnswerOf(t, c.checkRuns, openHead, nil)},
				}}
			},
			// The open pull request is stored at the commit the check runs were listed at, read
			// and judged by this build's rule, so no head refresh is due.
			seed: func(t *testing.T, rig *resultsReadsRig, issue string) {
				rig.defaultBranch(t, openHead)
				rig.head(t, resultsReadsHead{repo: openHead, number: resultsReadsRunsPull, sha: c.runsHead, issue: issue, state: "open"})
			},
			before: model.CommitAtBasis + " " + open, beforeCompared: "[" + open + "]",
			after: model.CommitAtBasis + " " + open, afterCompared: "[" + open + "]",
		},
		{
			name: "2 a merged head", project: "RRB", repo: mergedHead,
			verification: resultsReadsBeforeMerge, check: "k1", commit: c.head,
			github: func(t *testing.T, _ string) map[string]*resultsReadsRepo {
				return map[string]*resultsReadsRepo{mergedHead: {repository: repository(t, mergedHead), holds: []string{c.head}}}
			},
			// The merged pull request is stored with the time and the commit of its merge.
			seed: func(t *testing.T, rig *resultsReadsRig, issue string) {
				rig.defaultBranch(t, mergedHead)
				rig.head(t, mergedRow(mergedHead, issue))
			},
			before: model.CommitAtBasis + " " + merged, beforeCompared: "[" + merged + "]",
			after: model.CommitAtBasis + " " + merged, afterCompared: "[" + merged + "]",
		},
		{
			name: "3 a result commit with no stored pull request", project: "RRC", repo: noPull,
			verification: resultsReadsBeforeMerge, check: "k1", commit: c.head,
			// No stored row heads the commit, and GitHub failed to list its pull requests when the
			// result was recorded; from the pass on it names the captured merged pull request.
			github: func(t *testing.T, issue string) map[string]*resultsReadsRepo {
				return map[string]*resultsReadsRepo{noPull: {
					repository: repository(t, noPull), holds: []string{c.head},
					pulls: map[string][]byte{c.head: resultsReadsPullAnswer(t, c.commitPulls, noPull, issue, false)},
				}}
			},
			seed:   func(t *testing.T, rig *resultsReadsRig, _ string) { rig.defaultBranch(t, noPull) },
			owed:   []resultsReadsOwed{{kind: string(delivery.OwedCommitPulls), repo: noPull, sha: c.head}},
			before: unknown, beforeCompared: "nothing (" + model.ReasonReadFailed + ")",
			after: model.CommitAtBasis + " " + merged, afterCompared: "[" + merged + "]",
		},
		{
			name: "4 a linked pull request with no stored head", project: "RRD", repo: linkedOwn, linked: linkedTools,
			verification: resultsReadsBeforeMerge, check: "k1", commit: c.head,
			// The issue's own repository does not hold the captured head and linkedTools does; the
			// issue links linkedTools' pull request, open, of which no row is stored, and its own
			// open pull request is stored at another commit. The record takes the result to be of
			// linkedTools, where GitHub failed to list the commit's pull requests then; from the
			// pass on it names the linked pull request, open at the commit.
			github: func(t *testing.T, issue string) map[string]*resultsReadsRepo {
				return map[string]*resultsReadsRepo{
					linkedOwn: {repository: repository(t, linkedOwn), holds: []string{c.runsHead}},
					linkedTools: {
						repository: repository(t, linkedTools), holds: []string{c.head},
						pull:  map[int][]byte{c.number: resultsReadsPullAnswer(t, c.pull, linkedTools, issue, true)},
						pulls: map[string][]byte{c.head: resultsReadsPullAnswer(t, c.commitPulls, linkedTools, issue, true)},
					},
				}
			},
			seed: func(t *testing.T, rig *resultsReadsRig, issue string) {
				rig.defaultBranch(t, linkedOwn, linkedTools)
				rig.head(t, resultsReadsHead{repo: linkedOwn, number: ownNumber, sha: c.runsHead, issue: issue, state: "open"})
			},
			owed:   []resultsReadsOwed{{kind: string(delivery.OwedCommitPulls), repo: linkedTools, sha: c.head}},
			before: unknown + " of " + linkedTools, beforeCompared: fmt.Sprintf("[pull request %d at %.7s]", ownNumber, c.runsHead),
			after:        fmt.Sprintf("%s pull request %d at %.7s of %s", model.CommitAtBasis, c.number, c.head, linkedTools),
			linkedNumber: c.number,
		},
		{
			name: "5 a repository with no stored default branch", project: "RRE", repo: noDefaultBranch,
			verification: resultsReadsDefaultBranch, check: "d1", commit: c.merge,
			github: func(t *testing.T, _ string) map[string]*resultsReadsRepo {
				return map[string]*resultsReadsRepo{noDefaultBranch: {repository: repository(t, noDefaultBranch), holds: []string{c.merge}}}
			},
			// A stored yes places the merge commit on the default branch: the default branch is
			// the one answer missing.
			seed:   func(t *testing.T, rig *resultsReadsRig, _ string) { rig.onBranch(t, noDefaultBranch, c.merge) },
			owed:   []resultsReadsOwed{{kind: string(delivery.OwedDefaultBranch), repo: noDefaultBranch}},
			before: unknown, beforeCompared: "nothing (" + model.ReasonReadFailed + ")",
			after: atBranch, afterCompared: "[" + branch + "]",
		},
		{
			name: "6 a commit with no stored branch answer", project: "RRF", repo: noBranchAnswer,
			verification: resultsReadsDefaultBranch, check: "d1", commit: c.merge,
			github: func(t *testing.T, _ string) map[string]*resultsReadsRepo {
				return map[string]*resultsReadsRepo{noBranchAnswer: {
					repository: repository(t, noBranchAnswer), holds: []string{c.merge},
					compare: map[string][]byte{c.branch + "..." + c.merge: resultsReadsAnswerOf(t, c.compare, noBranchAnswer, nil)},
				}}
			},
			// The default branch is stored, and no row says whether it carries the merge commit.
			seed:   func(t *testing.T, rig *resultsReadsRig, _ string) { rig.defaultBranch(t, noBranchAnswer) },
			owed:   []resultsReadsOwed{{kind: string(delivery.OwedCommitOnBranch), repo: noBranchAnswer, ref: c.branch, sha: c.merge}},
			before: unknown, beforeCompared: "[" + branch + "]",
			after: atBranch, afterCompared: "[" + branch + "]",
		},
		{
			name: "7 a commit and merge pair with no stored hold answer", project: "RRG", repo: noHoldAnswer,
			verification: resultsReadsAfterMerge, check: "m1", commit: c.trunk,
			// The captured compare of the default branch's head with the merge commit answers
			// whether that head's history holds it.
			github: func(t *testing.T, _ string) map[string]*resultsReadsRepo {
				return map[string]*resultsReadsRepo{noHoldAnswer: {
					repository: repository(t, noHoldAnswer), holds: []string{c.trunk},
					compare: map[string][]byte{c.trunk + "..." + c.merge: resultsReadsAnswerOf(t, c.compare, noHoldAnswer, nil)},
				}}
			},
			// The pull request merged into the default branch as the merge commit, and a stored yes
			// places the default branch's head on it. No row says whether that head holds the merge.
			seed: func(t *testing.T, rig *resultsReadsRig, issue string) {
				rig.defaultBranch(t, noHoldAnswer)
				rig.head(t, mergedRow(noHoldAnswer, issue))
				rig.onBranch(t, noHoldAnswer, c.trunk)
			},
			owed:   []resultsReadsOwed{{kind: string(delivery.OwedCommitHolds), repo: noHoldAnswer, ref: c.merge, sha: c.trunk}},
			before: unknown, beforeCompared: "[" + held + "]",
			after: atMerge, afterCompared: "[" + held + "]",
		},
		{
			name: "8 a merged pull request with no stored merge time or merge commit", project: "RRH", repo: mergeUnknown,
			verification: resultsReadsAfterMerge, check: "m1", commit: c.merge,
			github: func(t *testing.T, issue string) map[string]*resultsReadsRepo {
				return map[string]*resultsReadsRepo{mergeUnknown: {
					repository: repository(t, mergeUnknown), holds: []string{c.merge},
					pull: map[int][]byte{c.number: resultsReadsPullAnswer(t, c.pull, mergeUnknown, issue, false)},
				}}
			},
			// The pull request is stored merged into the default branch with neither the time nor
			// the commit of its merge, and no event time, and a stored yes places the merge commit
			// on the default branch.
			seed: func(t *testing.T, rig *resultsReadsRig, issue string) {
				rig.defaultBranch(t, mergeUnknown)
				rig.head(t, resultsReadsHead{repo: mergeUnknown, number: c.number, sha: c.head, issue: issue, state: "merged"})
				rig.onBranch(t, mergeUnknown, c.merge)
			},
			owed:   []resultsReadsOwed{{kind: string(delivery.OwedMergedPullRequest), repo: mergeUnknown, number: c.number}},
			before: unknown, beforeCompared: "[" + branch + "]",
			after: atMerge, afterCompared: "[" + held + "]",
		},
	}
}

// resultsReadsSeeded is what a state's first subtest made: the issue and the id of its result.
type resultsReadsSeeded struct {
	issue, result string
}

// resultsReadsRig is the test's process, its database, its stand-in GitHub, its session of leases
// and the dispatch command.
type resultsReadsRig struct {
	ctx      context.Context
	capture  resultsReadsCapture
	database *store.Store
	process  *dispatchProcess
	github   *resultsReadsGitHub
	leases   *resultsReadsLeases
	cli, bun string
}

// resultsReadsHead is one pull_request_heads row a state stores: read now, judged by this build's
// rule (delivery.AttributionRuleVersion), and attributed to issue, so the reconcile's head pass
// does not read it (delivery.ListStalePullRequestHeads).
type resultsReadsHead struct {
	repo       string
	number     int
	sha, issue string
	state      string
	mergedAt   *time.Time
	merge      string
	eventAt    *time.Time
}

func (rig *resultsReadsRig) exec(t *testing.T, what, sql string, args ...any) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(rig.ctx, sql, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// defaultBranch stores the captured default branch of each of repos, readable and read now by the
// database's clock, as the delivery reconcile stores GitHub's answer.
func (rig *resultsReadsRig) defaultBranch(t *testing.T, repos ...string) {
	t.Helper()
	for _, repo := range repos {
		rig.exec(t, "store the default branch of "+repo, `
			insert into repository_default_branches (repo, branch, readable, read_at)
			values (lower($1), $2, true, clock_timestamp())
		`, repo, rig.capture.branch)
	}
}

// onBranch stores that the default branch of repo carries sha, a yes kept for good.
func (rig *resultsReadsRig) onBranch(t *testing.T, repo, sha string) {
	t.Helper()
	rig.exec(t, fmt.Sprintf("store that %s of %s carries %.7s", rig.capture.branch, repo, sha), `
		insert into branch_commits (repo, branch, sha, on_branch, checked_at)
		values (lower($1), $2, $3, true, clock_timestamp())
	`, repo, rig.capture.branch, sha)
}

// head stores row.
func (rig *resultsReadsRig) head(t *testing.T, row resultsReadsHead) {
	t.Helper()
	rig.exec(t, fmt.Sprintf("store the head of %s#%d", row.repo, row.number), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, title, url,
			event_at, checked_at, merged_at, merge_commit_sha, attribution_rule)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, clock_timestamp(), $11, $12, $13)
	`, row.repo, row.number, row.sha, rig.capture.headRef, rig.capture.branch, row.state, row.issue,
		row.issue+": "+rig.capture.title, fmt.Sprintf("https://github.com/%s/pull/%d", row.repo, row.number),
		row.eventAt, row.mergedAt, row.merge, delivery.AttributionRuleVersion)
}

// seed makes the state's project, whose default repository is the state's, and its issue with the
// state's Verification document; makes the stand-in answer the state's repositories; stores the
// state's rows and links; and records a pass of the state's check at its commit, as a person does.
// The record reads GitHub itself (its refusal of an unknown commit and its read-through of the
// commit's pull requests), which no window counts.
func (rig *resultsReadsRig) seed(t *testing.T, state resultsReadsState) resultsReadsSeeded {
	t.Helper()
	rig.process.createProject(t, state.project, "Results reads "+state.project)
	rig.process.call(t, http.MethodPut, "/api/v1/projects/"+state.project+"/default-repository",
		fmt.Sprintf(`{"repo":%q}`, state.repo), http.StatusOK)
	issue, _ := rig.process.createIssueIn(t, state.project, "Read the results of state "+state.name, "A spec\n")
	rig.process.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts",
		resultsReadsJSON(t, map[string]string{"name": "verification.md", "content": state.verification}), http.StatusCreated)
	for repo, answers := range state.github(t, issue) {
		rig.github.add(repo, answers)
	}
	state.seed(t, rig, issue)
	if state.linked != "" {
		link := fmt.Sprintf("https://github.com/%s/pull/%d", state.linked, state.linkedNumber)
		rig.process.call(t, http.MethodPatch, "/api/v1/issues/"+issue,
			resultsReadsJSON(t, map[string]any{"external_links": []map[string]string{{"url": link}}}), http.StatusOK)
	}
	mark := rig.github.mark()
	recorded := rig.process.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/results", resultsReadsJSON(t, map[string]string{
		"check": state.check, "verdict": "pass", "commit": state.commit,
		"negative_control": "Broke what the check proves and the run failed.",
	}), http.StatusCreated)
	var result struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	if err := json.Unmarshal(recorded, &result); err != nil || result.Result.ID == "" {
		t.Fatalf("decode the recorded result of %s: %v: %s", issue, err, recorded)
	}
	t.Logf("github requests: state=%q the record of %s at %.7s on %s sent %s",
		state.name, state.check, state.commit, issue, resultsReadsRoutes(rig.github.since(mark)))
	return resultsReadsSeeded{issue: issue, result: result.Result.ID}
}

func resultsReadsJSON(t *testing.T, body any) string {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// resultsReadsAnswer is `dispatch results --json`: GET /api/v1/issues/{key}/results whole.
type resultsReadsAnswer struct {
	Issue  string                    `json:"issue"`
	Checks []displaymodel.CheckBlock `json:"checks"`
}

// results runs `dispatch results --issue <issue> --json` against the process, with an environment
// of the test's own alone: its home, its session, the process's URL and the shared agent token.
func (rig *resultsReadsRig) results(t *testing.T, issue string) resultsReadsAnswer {
	t.Helper()
	home := t.TempDir()
	cmd := exec.CommandContext(rig.ctx, rig.bun, rig.cli, "results", "--issue", issue, "--json")
	cmd.Dir = home
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "TMPDIR=" + home,
		"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=" + resultsReadsSession,
		"DISPATCH_URL=" + rig.process.url(""), "DISPATCH_TOKEN=" + dispatchTestAgentToken,
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("dispatch results --issue %s --json: %v\n%s%s", issue, err, stdout.String(), stderr.String())
	}
	var answer resultsReadsAnswer
	if err := json.Unmarshal(stdout.Bytes(), &answer); err != nil || answer.Issue != issue {
		t.Fatalf("decode dispatch results --issue %s --json: %v\n%s", issue, err, stdout.String())
	}
	return answer
}

// read is one `dispatch results` of the state's issue, when naming which, counted by the stand-in
// from just before the command starts to its exit. It logs what the read sent GitHub and fails the
// test naming each request that is neither the check-run read of a commit of the state's
// repositories nor that read's installation or token, and stops there.
func (rig *resultsReadsRig) read(t *testing.T, state resultsReadsState, issue, when string) resultsReadsAnswer {
	t.Helper()
	mark := rig.github.mark()
	answer := rig.results(t, issue)
	sent := rig.github.since(mark)
	t.Logf("github requests: state=%q read=%s %s", state.name, when, resultsReadsRoutes(sent))
	forbidden := false
	for _, request := range sent {
		if !resultsReadsTheCheckRunRead(request, state.repos()) {
			forbidden = true
			t.Errorf("state %q: the %s results read of %s sent GitHub %s; a results read sends GitHub only the check-run read (GET /repos/{owner}/{repo}/commits/{sha}/check-runs) and the installation token it needs (GET /repos/{owner}/{repo}/installation, POST /app/installations/{id}/access_tokens)",
				state.name, when, issue, request)
		}
	}
	if forbidden {
		t.FailNow()
	}
	if state.ci && !slices.ContainsFunc(sent, func(request resultsReadsRequest) bool { return strings.HasSuffix(request.path, "/check-runs") }) {
		t.Errorf("state %q: the %s results read of %s sent GitHub no check-run read, which its check CI proves needs: %s", state.name, when, issue, resultsReadsRoutes(sent))
	}
	return answer
}

// resultsReadsTheCheckRunRead is whether request is one a results read may send GitHub: the
// check-run read of a commit of one of repos, that repository's installation, or the token mint.
func resultsReadsTheCheckRunRead(request resultsReadsRequest, repos []string) bool {
	if request.method == http.MethodPost {
		return request.path == resultsReadsTokenMint
	}
	if request.method != http.MethodGet {
		return false
	}
	for _, repo := range repos {
		rest, of := strings.CutPrefix(request.path, "/repos/"+repo+"/")
		if !of {
			continue
		}
		if rest == "installation" {
			return true
		}
		if parts := strings.Split(rest, "/"); len(parts) == 3 && parts[0] == "commits" && parts[2] == "check-runs" {
			return true
		}
	}
	return false
}

// requireStands fails the test unless the state's result stands where want says in answer, its
// check compared with what wantCompared says where it is not "", and, for the state whose check
// CI proves, that check passed at the open head through the captured run.
func (rig *resultsReadsRig) requireStands(t *testing.T, state resultsReadsState, answer resultsReadsAnswer, resultID, when, want, wantCompared string) {
	t.Helper()
	check := resultsReadsCheckOf(t, answer, state.check)
	var stands *model.ResultCommitStands
	found := false
	for _, result := range check.Results {
		if result.ID == resultID {
			stands, found = result.CommitStands, true
		}
	}
	if !found {
		t.Fatalf("state %q: the %s read's %s holds no result %s: %+v", state.name, when, state.check, resultID, check.Results)
	}
	if got := resultsReadsStandsText(stands); got != want {
		t.Errorf("state %q: the %s read stands the result of %s at %.7s %s, want %s", state.name, when, state.check, state.commit, got, want)
	}
	if got := resultsReadsComparedText(check); wantCompared != "" && got != wantCompared {
		t.Errorf("state %q: the %s read compares %s with %s, want %s", state.name, when, state.check, got, wantCompared)
	}
	if !state.ci {
		return
	}
	proved := resultsReadsCheckOf(t, answer, "c1")
	ciState, ciResult := model.CIStatePass, fmt.Sprintf("ci-run:%d", rig.capture.ciRunID)
	if ci := proved.CI; ci == nil || ci.Run != resultsReadsCIRun || ci.State != ciState || ci.Commit != rig.capture.runsHead || ci.Result != ciResult {
		t.Errorf("state %q: the %s read answers c1's CI as %+v, want run %s %s at %.7s, deriving %s", state.name, when, proved.CI, resultsReadsCIRun, ciState, rig.capture.runsHead, ciResult)
	}
	if proved.PassStands.Answer != model.PassStandsYes {
		t.Errorf("state %q: the %s read answers c1's pass_stands %+v, want %s", state.name, when, proved.PassStands, model.PassStandsYes)
	}
}

func resultsReadsCheckOf(t *testing.T, answer resultsReadsAnswer, blockID string) displaymodel.CheckBlock {
	t.Helper()
	for _, check := range answer.Checks {
		if check.BlockID == blockID {
			return check
		}
	}
	t.Fatalf("the results of %s hold no check %s: %+v", answer.Issue, blockID, answer.Checks)
	return displaymodel.CheckBlock{}
}

// resultsReadsStandsText is where a result's commit stands, in short: the answer, the basis it
// stands at, the reason it is not known, and the linked repository an answer is about.
func resultsReadsStandsText(stands *model.ResultCommitStands) string {
	if stands == nil {
		return "no commit_stands"
	}
	text := stands.Answer
	if stands.Basis != nil {
		text += " " + resultsReadsBasisText(*stands.Basis)
	}
	if stands.Reason != "" {
		text += " (" + stands.Reason + ")"
	}
	if stands.Repo != "" {
		text += " of " + strings.ToLower(stands.Repo)
	}
	return text
}

// resultsReadsComparedText is what a check compared its results with, in short: each basis, or
// nothing with the reason.
func resultsReadsComparedText(check displaymodel.CheckBlock) string {
	if len(check.ComparedWith) == 0 {
		return "nothing (" + check.ComparedNothing + ")"
	}
	bases := make([]string, 0, len(check.ComparedWith))
	for _, basis := range check.ComparedWith {
		bases = append(bases, resultsReadsBasisText(basis))
	}
	return "[" + strings.Join(bases, "; ") + "]"
}

// resultsReadsBasisText is a basis in short: a pull request with its head, and whether it merged,
// a branch with the merge a commit of it must hold, or a commit, each with the linked repository
// it is of.
func resultsReadsBasisText(basis model.CheckBasis) string {
	var text string
	switch {
	case basis.PullRequest != nil:
		text = fmt.Sprintf("pull request %d at %.7s", *basis.PullRequest, basis.Commit)
		if basis.Merged {
			text += ", merged"
		}
	case basis.Branch != "":
		text = "branch " + basis.Branch
		if basis.MergeCommit != "" {
			text += fmt.Sprintf(" holding merge %.7s", basis.MergeCommit)
		}
	default:
		text = fmt.Sprintf("commit %.7s", basis.Commit)
	}
	if basis.Repo != "" {
		text += " of " + strings.ToLower(basis.Repo)
	}
	return text
}

// owedReads is every row comparison_reads_owed holds, in key order.
func (rig *resultsReadsRig) owedReads(t *testing.T) []resultsReadsOwed {
	t.Helper()
	rows, err := rig.database.Pool.Query(rig.ctx, `
		select kind, repo, ref, sha, number, issue_keys, missing_issue_keys from comparison_reads_owed
		order by kind, repo, ref, sha, number
	`)
	if err != nil {
		t.Fatalf("read the owed GitHub reads (comparison_reads_owed): %v", err)
	}
	defer rows.Close()
	var owed []resultsReadsOwed
	for rows.Next() {
		var row resultsReadsOwed
		if err := rows.Scan(&row.kind, &row.repo, &row.ref, &row.sha, &row.number, &row.issues, &row.missing); err != nil {
			t.Fatalf("read an owed GitHub read: %v", err)
		}
		slices.Sort(row.issues)
		slices.Sort(row.missing)
		owed = append(owed, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the owed GitHub reads (comparison_reads_owed): %v", err)
	}
	return owed
}

// requireOwed fails the test, naming what, unless the rows comparison_reads_owed holds for issue
// are exactly want, each owed by issue alone and held for it as missing.
func (rig *resultsReadsRig) requireOwed(t *testing.T, what, issue string, want ...resultsReadsOwed) {
	t.Helper()
	got := []string{}
	for _, row := range rig.owedReads(t) {
		if slices.Contains(row.issues, issue) {
			got = append(got, row.String())
		}
	}
	wanted := []string{}
	for _, row := range want {
		row.issues, row.missing = []string{issue}, []string{issue}
		wanted = append(wanted, row.String())
	}
	slices.Sort(got)
	slices.Sort(wanted)
	if !slices.Equal(got, wanted) {
		t.Errorf("%s left %s owing %v, want %v", what, issue, got, wanted)
	}
}

// landed is each issue.github_read_landed event of issue, in order, as its payload's kind and
// repository.
func (rig *resultsReadsRig) landed(t *testing.T, issue string) []string {
	t.Helper()
	rows, err := rig.database.Pool.Query(rig.ctx,
		`select payload from events where issue_key = $1 and type = $2 order by id`, issue, delivery.GitHubReadLandedEventType)
	if err != nil {
		t.Fatalf("read the %s events of %s: %v", delivery.GitHubReadLandedEventType, issue, err)
	}
	defer rows.Close()
	landed := []string{}
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("read a %s event of %s: %v", delivery.GitHubReadLandedEventType, issue, err)
		}
		var read delivery.IssueGitHubReadLandedEventPayload
		if err := json.Unmarshal(payload, &read); err != nil {
			t.Fatalf("decode the %s payload %s: %v", delivery.GitHubReadLandedEventType, payload, err)
		}
		landed = append(landed, fmt.Sprintf("kind %s, repo %s", read.Kind, read.Repo))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the %s events of %s: %v", delivery.GitHubReadLandedEventType, issue, err)
	}
	return landed
}

// deliveryAttempt is the delivery reconcile's newest attempt at reading GitHub as
// github_read_attempts holds it, and whether it holds one.
func (rig *resultsReadsRig) deliveryAttempt(t *testing.T) (githubreads.Recorded, bool) {
	t.Helper()
	rows, err := store.NewGitHubReadAttempts(rig.database.Pool).All(rig.ctx)
	if err != nil {
		t.Fatalf("read the record of GitHub reads (github_read_attempts): %v", err)
	}
	for _, row := range rows {
		if row.Read == githubreads.DeliveryReconcile {
			return row, true
		}
	}
	return githubreads.Recorded{}, false
}

// onePass lets the delivery reconcile make one pass and fails the test unless that pass read
// GitHub once for each owed row, beside only the installation and token setup those reads need,
// landed every one, and recorded itself.
//
// The test gives the lease back with the stand-in armed: the loop's next tick (every 2 s) takes
// the lease and runs the pass, whose first GitHub request the stand-in holds. With the pass held
// there, inside its lease, the test's session queues for the lease (pg_advisory_lock), and the test
// waits until Postgres shows that take waiting behind another backend. Then it lets the request go.
// The pass gives the lease back as it ends, and Postgres hands it to the queued take at that unlock,
// so the loop's next tick finds it held, as it found it before. The window of the pass is every
// request from the lease's release to the queued take's end.
func (rig *resultsReadsRig) onePass(t *testing.T, states []resultsReadsState, seeded []resultsReadsSeeded) {
	t.Helper()
	ranLine := []string{`msg="dispatch duty: leased pass ran"`, "lease=" + resultsReadsDrainLease}
	owedLine := `msg="dispatch delivery: owed comparison reads"`

	owed := rig.owedReads(t)
	got, want := []string{}, []string{}
	for _, row := range owed {
		got = append(got, row.String())
	}
	for i, state := range states {
		for _, row := range state.owed {
			row.issues, row.missing = []string{seeded[i].issue}, []string{seeded[i].issue}
			want = append(want, row.String())
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) || len(owed) == 0 {
		t.Fatalf("before the pass comparison_reads_owed holds %v, want %v", got, want)
	}
	// The loop ticks and skips while the test holds its lease, and no pass of it has run.
	rig.process.awaitLog(t, `msg="dispatch duty: leased pass skipped"`, "lease="+resultsReadsDrainLease)
	if ran := rig.process.logLines(ranLine...); len(ran) > 0 {
		t.Fatalf("a delivery reconcile pass ran while the test held its lease:\n%s", strings.Join(ran, "\n"))
	}
	if attempt, recorded := rig.deliveryAttempt(t); recorded {
		t.Fatalf("github_read_attempts holds a delivery reconcile attempt before its first pass: %+v", attempt)
	}
	var released time.Time
	if err := rig.database.Pool.QueryRow(rig.ctx, `select clock_timestamp()`).Scan(&released); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}

	mark := rig.github.mark()
	rig.github.namePulls()
	rig.github.arm()
	rig.leases.free(t, rig.ctx, resultsReadsDrainLease)
	held := testwait.Until(t, "the delivery reconcile's pass to send GitHub its first request", func() (string, bool) {
		select {
		case request := <-rig.github.arrived:
			return request, true
		default:
		}
		if ran := rig.process.logLines(owedLine); len(ran) > 0 {
			t.Fatalf("a delivery reconcile pass read the owed reads and sent GitHub nothing:\n%s", strings.Join(ran, "\n"))
		}
		select {
		case <-rig.process.Exited:
			t.Fatalf("Dispatch exited (%v) before its delivery reconcile sent GitHub a request", rig.process.Cmd.ProcessState)
		default:
		}
		return "no request yet", false
	})
	queued := rig.leases.queue(resultsReadsDrainLease)
	blockers := rig.leases.awaitQueued(t, rig.ctx, rig.database, held)
	t.Logf("the stand-in holds %s while the test's session (backend %d) waits for the %q lease behind backend %v",
		held, rig.leases.pid, resultsReadsDrainLease, blockers)
	rig.github.open()
	if err := testwait.Receive(t, "the pass to give its lease back to the test's queued take", queued); err != nil {
		rig.leases.ended(err)
		t.Fatalf("the test's queued take of the %q lease failed: %v", resultsReadsDrainLease, err)
	}
	rig.leases.ended(nil)
	sent := rig.github.since(mark)
	t.Logf("github requests: the delivery reconcile's pass sent %s", resultsReadsRoutes(sent))

	// The pass wrote both lines before it gave the lease back, and no other pass can run while
	// the test holds it, so once each has arrived, the count is final.
	lines := testwait.Until(t, "the pass's line of the owed reads and its line of the leased pass", func() ([]string, bool) {
		owedLines, ranLines := rig.process.logLines(owedLine), rig.process.logLines(ranLine...)
		return append(owedLines, ranLines...), len(owedLines) > 0 && len(ranLines) > 0
	})
	owedLines, ranLines := rig.process.logLines(owedLine), rig.process.logLines(ranLine...)
	if len(owedLines) != 1 || len(ranLines) != 1 {
		t.Errorf("the process logged %d lines of the owed reads and %d of a leased pass, want one pass's one of each:\n%s",
			len(owedLines), len(ranLines), strings.Join(lines, "\n"))
	}
	if len(owedLines) > 0 {
		attributes := logAttributes(owedLines[0])
		count := strconv.Itoa(len(owed))
		for name, want := range map[string]string{"read": count, "landed": count, "failed": "0", "left": "0"} {
			if attributes[name] != want {
				t.Errorf("the pass's line of the owed reads says %s=%s, want %s: %s", name, attributes[name], want, owedLines[0])
			}
		}
	}
	if attempt, recorded := rig.deliveryAttempt(t); !recorded || !attempt.Succeeded || attempt.At.Before(released) {
		t.Errorf("github_read_attempts holds the delivery reconcile's attempt %+v (held: %t), want one that succeeded, recorded after the lease's release at %s",
			attempt, recorded, released.Format(time.RFC3339Nano))
	}
	if left := rig.owedReads(t); len(left) > 0 {
		t.Errorf("after the pass comparison_reads_owed holds %v, want nothing", left)
	}

	// Each request of the window is the read of an owed row, the installation of an owed row's
	// repository or the token mint those reads need, the commits of a pull request an owed read
	// attributes (a commit's pull requests, or a merged pull request), a head refresh, or none of
	// these.
	keys, repos, pullsRepos := map[string]string{}, map[string]bool{}, map[string]bool{}
	for _, row := range owed {
		keys[row.route()] = row.key()
		repos[row.repo] = true
		if row.kind == string(delivery.OwedCommitPulls) || row.kind == string(delivery.OwedMergedPullRequest) {
			pullsRepos[row.repo] = true
		}
	}
	reads, setup, attribution := map[string]int{}, map[string]int{}, map[string]int{}
	for _, request := range sent {
		route := request.route()
		if key, owes := keys[route]; owes {
			reads[key]++
			continue
		}
		switch {
		case request.method == http.MethodGet && resultsReadsPullCommits(request.path, pullsRepos):
			// An owed read attributes each pull request it reads, and reads its commits where their
			// trailers can still decide (delivery's attributeHead).
			attribution[route]++
		case request.method == http.MethodPost && request.path == resultsReadsTokenMint:
			setup[route]++
		case request.method == http.MethodGet && resultsReadsInstallationOf(request.path, repos):
			setup[route]++
		case request.method == http.MethodGet && resultsReadsPullRead(request.path):
			t.Errorf("the pass refreshed the head of %s, which no owed read names: every stored head is read and judged by this build's rule, so no head refresh was due", request)
		default:
			t.Errorf("the pass sent GitHub %s, which no owed read, and no installation token an owed read needs, sends", request)
		}
	}
	for _, row := range owed {
		if reads[row.key()] != 1 {
			t.Errorf("the pass sent GitHub %d reads of the owed %s (%s), want one", reads[row.key()], row.key(), row.route())
		}
	}
	for route, count := range setup {
		t.Logf("the pass's installation and token setup: %s=%d", route, count)
		if count > 1 {
			t.Errorf("the pass sent GitHub %s %d times; the App's client keeps an installation and its token once read", route, count)
		}
	}
	for route, count := range attribution {
		if count > 1 {
			t.Errorf("the pass sent GitHub %s %d times, want the one page of commits the pull request holds", route, count)
		}
	}
}

// resultsReadsPullCommits is whether path is GET /repos/{owner}/{repo}/pulls/{number}/commits of
// one of repos: the commit page an attribution of that pull request reads.
func resultsReadsPullCommits(path string, repos map[string]bool) bool {
	path, _, _ = strings.Cut(path, "?")
	parts := strings.Split(strings.TrimPrefix(path, "/repos/"), "/")
	if len(parts) != 5 || parts[2] != "pulls" || parts[4] != "commits" {
		return false
	}
	_, err := strconv.Atoi(parts[3])
	return err == nil && repos[parts[0]+"/"+parts[1]]
}

// resultsReadsInstallationOf is whether path is GET /repos/{owner}/{repo}/installation of one of
// repos: the installation lookup a read of that repository's token makes.
func resultsReadsInstallationOf(path string, repos map[string]bool) bool {
	repo, isRepository := strings.CutPrefix(path, "/repos/")
	repo, isInstallation := strings.CutSuffix(repo, "/installation")
	return isRepository && isInstallation && repos[repo]
}

// resultsReadsPullRead is whether path is GET /repos/{owner}/{repo}/pulls/{number}: the read of
// one pull request, which the reconcile's head pass makes of a head that is due.
func resultsReadsPullRead(path string) bool {
	parts := strings.Split(strings.TrimPrefix(path, "/repos/"), "/")
	if len(parts) != 4 || parts[2] != "pulls" {
		return false
	}
	_, err := strconv.Atoi(parts[3])
	return err == nil
}
