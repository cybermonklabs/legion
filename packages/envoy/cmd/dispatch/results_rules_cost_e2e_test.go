//go:build e2e

package main

// The live proof of INFRA-7388's check c-read-cost-surface: envoy-dispatch built from main at the
// pull request's base commit and this checkout's envoy-dispatch run in turn, each on a database of
// its own with the same fixture, behind the harness's listener and loopback GitHub
// (results_rules_e2e_test.go), and each answers the same marked results requests and imports a
// head that moved with its .dispatch files unchanged. The test compares the db_calls of the two
// builds' request lines and the requests each loopback GitHub recorded during each step.
//
// From packages/envoy, with DISPATCH_TEST_DATABASE_URL naming a Postgres server and bun on PATH:
//
//	go test -tags e2e -count=1 -run '^TestResultsRulesCostNoRequestAndOneStatement$' ./cmd/dispatch/
//
// The base commit is the one BASELINE_SHA names (testbaseline.Variable) where it is set, and
// otherwise this checkout's `git merge-base HEAD origin/main` (baseDispatchCommit). A control of a
// server change names the envoy-dispatch of its changed tree in SERVED_ADDRESSES_E2E_DISPATCH_BIN
// (e2eDispatchBinEnv), which the head's processes then run, and SERVED_ADDRESSES_E2E_BASE_BIN
// (e2eBaseBinEnv) can name the base commit's, built once, in place of the test's own build.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testbaseline"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// baseDispatch is envoy-dispatch built from the pull request's base commit, once per test process
// (baseDispatchBinary): "" until a build has succeeded.
var baseDispatch struct {
	sync.Mutex
	commit, binary string
}

// baseDispatchBinary answers the pull request's base commit (baseDispatchCommit) and its
// envoy-dispatch: the one e2eBaseBinEnv names, or else the one built from that commit's own tree,
// which git archive writes into a directory of the test's own, stamped with the commit as the image
// build stamps one. -trimpath keeps the source's directory out of the build's cache keys, so a
// later run's build of the same commit reuses the compiles of an earlier one.
func baseDispatchBinary(t *testing.T) (commit, binary string) {
	t.Helper()
	baseDispatch.Lock()
	defer baseDispatch.Unlock()
	if baseDispatch.binary != "" {
		return baseDispatch.commit, baseDispatch.binary
	}
	commit = baseDispatchCommit(t)
	if named := os.Getenv(e2eBaseBinEnv); named != "" {
		baseDispatch.commit, baseDispatch.binary = commit, named
		return commit, named
	}
	root := costGit(t, ".", "rev-parse", "--show-toplevel")
	source := t.TempDir()
	archive := exec.Command("git", "-C", root, "archive", commit)
	archive.Dir = root
	extract := exec.Command("tar", "-x", "-C", source)
	pipe, err := archive.StdoutPipe()
	if err != nil {
		t.Fatalf("read the tree of %s: %v", commit, err)
	}
	var problems strings.Builder
	archive.Stderr = &problems
	extract.Stdin = pipe
	if err := extract.Start(); err != nil {
		t.Fatalf("extract the tree of %s: %v", commit, err)
	}
	if err := archive.Run(); err != nil {
		t.Fatalf("read the tree of %s: %v\n%s", commit, err, problems.String())
	}
	if err := extract.Wait(); err != nil {
		t.Fatalf("extract the tree of %s: %v", commit, err)
	}
	binary = cmdtest.BuildCommand(t, cmdtest.Command{
		Name:   "envoy-dispatch-base",
		Dir:    filepath.Join(source, "packages", "envoy"),
		Target: "./cmd/dispatch",
		Flags:  []string{"-trimpath", "-ldflags", "-X main.buildCommit=" + commit},
		Env:    append(os.Environ(), "GOWORK="+filepath.Join(source, "go.work")),
	})
	baseDispatch.commit, baseDispatch.binary = commit, binary
	return commit, binary
}

// baseDispatchCommit is the commit the pull request's diff starts from: the one BASELINE_SHA names
// where it is set, and otherwise the merge base of this checkout's HEAD and origin/main, so the
// check's run command, which names no commit, reads the base of whatever main the branch last
// merged.
func baseDispatchCommit(t *testing.T) string {
	t.Helper()
	if strings.TrimSpace(os.Getenv(testbaseline.Variable)) != "" {
		return testbaseline.Commit(t)
	}
	return costGit(t, ".", "merge-base", "HEAD", "origin/main")
}

// costGit is what git writes to stdout for args, run in dir, trimmed.
func costGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var problems strings.Builder
	cmd.Stderr = &problems
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(problems.String()))
	}
	return strings.TrimSpace(string(out))
}

// The fixture's names: the project whose default repository is rulesRepo, whose architecture
// source imports rulesRepo's main and whose issues hold the checks CI proves, and the project of
// the issue whose one check CI proves nothing, which names no repository, so the result the
// fixture records there asks GitHub nothing.
const (
	costProject     = "RCA"
	costNoneProject = "RCN"
	costBuildJob    = "build / test"
	costLintJob     = "lint / lint"
	// costNamedWorkflow is the workflow the map names for costBuildJob; costOtherWorkflow ran a
	// job of the same name in a suite of its own at each head.
	costNamedWorkflow = ".github/workflows/ci.yaml"
	costOtherWorkflow = ".github/workflows/by-hand.yaml"
	costStarted       = "2026-12-03T09:00:00Z"
	costJobStarted    = "2026-12-03T09:01:00Z"
)

// costChecksFile is rulesRepo's .dispatch/ci-checks.yaml at both commits main points at.
var costChecksFile = fmt.Sprintf("app_id: 15368\nworkflows:\n  %s: %s\n", costBuildJob, costNamedWorkflow)

// The commits main points at: before at the fixture and the first sync, and moved for the sync of
// the moved head, whose .dispatch is before's.
var (
	costCommitBefore   = costCommit(9001)
	costCommitMoved    = costCommit(9002)
	costRecordedCommit = costCommit(9003)
)

// costCommit is a commit id of the fixture whose last digits are n.
func costCommit(n int) string { return fmt.Sprintf("7388%036d", n) }

// costHead is one pull request head of the fixture. At each, costBuildJob ran in the suite of
// costNamedWorkflow and in the suite of costOtherWorkflow, and costLintJob in the first: the named
// run has the higher id, so the base's rule (the run of the highest id) and the map's workflow pick
// the same run. recorded says whether the harness posts the head's workflow_run deliveries to the
// listener.
type costHead struct {
	number   int
	recorded bool
	// named is the conclusion of costBuildJob's run of costNamedWorkflow.
	named string
}

// costHeads are the four heads of the issue whose checks CI proves, each recorded, the newest
// failing costBuildJob, and the fifth head, of an issue of its own, which no delivery recorded.
var costHeads = []costHead{
	{number: 71, recorded: true, named: "success"},
	{number: 72, recorded: true, named: "success"},
	{number: 73, recorded: true, named: "success"},
	{number: 74, recorded: true, named: "failure"},
	{number: 75, recorded: false, named: "success"},
}

func (h costHead) commit() string { return costCommit(h.number) }

// The ids of the head's two suites, its two workflow runs and its three check runs.
func (h costHead) namedSuite() int64 { return int64(73880000 + 10*h.number + 1) }
func (h costHead) otherSuite() int64 { return int64(73880000 + 10*h.number + 2) }
func (h costHead) namedRunID() int64 { return int64(48800000 + 10*h.number + 1) }
func (h costHead) otherRunID() int64 { return int64(48800000 + 10*h.number + 2) }
func (h costHead) otherBuild() int64 { return int64(100*h.number + 1) }
func (h costHead) namedBuild() int64 { return int64(100*h.number + 2) }
func (h costHead) lint() int64       { return int64(100*h.number + 3) }

// costDerived is the id of the result the read derives from check run id.
func costDerived(id int64) string { return "ci-run:" + strconv.FormatInt(id, 10) }

// workflowRuns are the head's two workflow runs, each at its first attempt.
func (h costHead) workflowRuns() []rulesWorkflowRun {
	return []rulesWorkflowRun{
		{ID: h.namedRunID(), CheckSuiteID: h.namedSuite(), Path: costNamedWorkflow, Event: "pull_request", RunAttempt: 1,
			RunStartedAt: costStarted, Conclusion: h.named},
		{ID: h.otherRunID(), CheckSuiteID: h.otherSuite(), Path: costOtherWorkflow, Event: "workflow_dispatch", RunAttempt: 1,
			RunStartedAt: costStarted, Conclusion: "success"},
	}
}

// checkRuns are the head's check runs, the lower id first.
func (h costHead) checkRuns() []map[string]any {
	return []map[string]any{
		rulesSuiteRun(h.otherBuild(), costBuildJob, "success", h.otherSuite(), costJobStarted),
		rulesSuiteRun(h.namedBuild(), costBuildJob, h.named, h.namedSuite(), costJobStarted),
		rulesSuiteRun(h.lint(), costLintJob, "success", h.namedSuite(), costJobStarted),
	}
}

// The steps whose requests each loopback GitHub records apart: the fixture's writes, the two
// syncs, and the marked reads.
const (
	costStepFixture = "the fixture"
	costStepImport  = "the first dispatch architecture-sync"
	costStepProved  = "the marked read of the issue whose checks CI proves at four recorded heads"
	costStepNone    = "the marked read of the issue whose check CI proves nothing"
	costStepFirst   = "the first marked read of the issue whose head no delivery recorded"
	costStepSecond  = "the second marked read of the issue whose head no delivery recorded"
	costStepMoved   = "the dispatch architecture-sync of the moved head"
)

// costRequest is one request a loopback GitHub answered and the step the test ran as it arrived
// ("" for none).
type costRequest struct {
	step, method, path string
	query              url.Values
}

// call is the request as two builds' records are compared: its method and its path.
func (r costRequest) call() string { return r.method + " " + r.path }

func (r costRequest) String() string {
	step := r.step
	if step == "" {
		step = "outside every step"
	}
	call := r.call()
	if len(r.query) > 0 {
		call += "?" + r.query.Encode()
	}
	return step + ": " + call
}

// costRecord is every request a build's loopback GitHub answered, in the order they arrived
// (githubtest.Spec.Record), each with the step the test was running then.
type costRecord struct {
	mu       sync.Mutex
	step     string
	requests []costRequest
}

func (r *costRecord) record(request *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, costRequest{step: r.step, method: request.Method, path: request.URL.Path, query: request.URL.Query()})
}

// during runs do as step: each request that arrives while it runs is recorded as that step's.
func (r *costRecord) during(step string, do func()) {
	r.mu.Lock()
	r.step = step
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.step = ""
		r.mu.Unlock()
	}()
	do()
}

// all is every request recorded so far, from the index since on.
func (r *costRecord) all(since int) []costRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.requests[min(since, len(r.requests)):])
}

// of is the requests recorded as step's, or outside every step where step is "".
func (r *costRecord) of(step string) []costRequest {
	var requests []costRequest
	for _, request := range r.all(0) {
		if request.step == step {
			requests = append(requests, request)
		}
	}
	return requests
}

func (r *costRecord) String() string {
	var text strings.Builder
	for _, request := range r.all(0) {
		text.WriteString(request.String() + "\n")
	}
	return text.String()
}

// costCalls are the method and path of each of requests, sorted: a read lists its heads beside
// each other, so their order is not the read's.
func costCalls(requests []costRequest) []string {
	calls := make([]string, len(requests))
	for i, request := range requests {
		calls[i] = request.call()
	}
	slices.Sort(calls)
	return calls
}

// costCount is how many of requests are GET path.
func costCount(requests []costRequest, path string) int {
	count := 0
	for _, request := range requests {
		if request.method == http.MethodGet && request.path == path {
			count++
		}
	}
	return count
}

// costPrefixed is how many of requests are a GET of a path that begins with prefix.
func costPrefixed(requests []costRequest, prefix string) int {
	count := 0
	for _, request := range requests {
		if request.method == http.MethodGet && strings.HasPrefix(request.path, prefix) {
			count++
		}
	}
	return count
}

// costWorkflowRunListings is the head_sha of each listing of a head's workflow runs among
// requests.
func costWorkflowRunListings(requests []costRequest) []string {
	var heads []string
	for _, request := range requests {
		if strings.HasSuffix(request.path, "/actions/runs") {
			heads = append(heads, request.query.Get("head_sha"))
		}
	}
	return heads
}

// The paths a read and an import ask rulesRepo for.
func costCheckRunsPath(commit string) string {
	return "/repos/" + rulesRepo + "/commits/" + commit + "/check-runs"
}

func costTreePath(commit, directory string) string {
	return "/repos/" + rulesRepo + "/git/trees/" + commit + ":" + directory
}

// costRateReading is the method and path of each request the rate reading makes at a process's
// start, with the App's own token: the only requests a build's loopback GitHub may answer outside
// the test's steps.
var costRateReading = []string{"GET /app/installations", "GET /app"}

// costRead is one marked read: the issue it read, the answer and the db_calls of its request line.
type costRead struct {
	issue, body string
	calls       int
}

// costBuild is one of the two builds, what it runs on, and what the test read of its run.
type costBuild struct {
	name string
	// base says the build is the base's, whose binary and commit the first step sets. The head's
	// binary is the one e2eDispatchBinEnv names, or "" for this checkout's, which
	// startDispatchProcessWith builds.
	base           bool
	commit, binary string
	databaseURL    string
	github         *rulesGitHub
	record         *costRecord
	env            map[string]string
	// proved, fifth and none are the fixture's issues: the one whose checks CI proves at four
	// recorded heads, the one whose check CI proves at the fifth head, and the one whose check
	// CI proves nothing.
	proved, fifth, none string
	reads               map[string]costRead
	// ran says the build's run reached its last step.
	ran bool
}

// newCostBuild is a build with its loopback GitHub, its GitHub App and its database, empty, with
// the leases of the background loops that call GitHub held on it before any of its processes
// starts (holdBackgroundLeases), until the test ends.
func newCostBuild(t *testing.T, name string, base bool) *costBuild {
	t.Helper()
	b := &costBuild{name: name, base: base, github: newRulesGitHub(t), record: &costRecord{}, reads: map[string]costRead{}}
	if !base {
		b.binary = os.Getenv(e2eDispatchBinEnv)
	}
	githubURL := githubtest.Server(t, githubtest.Spec{
		Record: func(r *http.Request) { b.github.record(r); b.record.record(r) },
		Handle: b.github.serve,
	})
	b.env = githubAppEnv(t, githubURL)
	// The import's pass at a process's start runs, or is skipped for the lease, before the test's
	// first step, so a pass the lease did not keep out is one the record shows.
	b.env["DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START"] = "1"
	// Each build migrates its own schema at its first start: a database of the other build's
	// schema holds tables the base does not know.
	b.databaseURL = storetest.Empty(t)
	holdBackgroundLeases(t, b.databaseURL)
	return b
}

// start starts the build's envoy-dispatch on its database and the NATS server natsURL, and returns
// once it is healthy, its rate reading has made both its requests and the architecture import's
// pass at its start has run or been skipped. provision provisions the stream, which a second start
// on the same NATS server finds in place.
func (b *costBuild) start(t *testing.T, natsURL string, provision bool) *dispatchProcess {
	t.Helper()
	since := len(b.record.all(0))
	process := startDispatchProcessWith(t, b.databaseURL, dispatchOptions{
		NATSURL: natsURL, SkipProvision: !provision, Env: b.env, Binary: b.binary,
	})
	logOutputOnFailure(t, "the "+b.name+"'s envoy-dispatch", process)
	process.waitHealthy(t)
	if b.base {
		var health struct {
			Commit string `json:"commit"`
		}
		answer := process.send(t, http.MethodGet, "/healthz", "", nil)
		if err := json.Unmarshal(answer.body, &health); err != nil || health.Commit != b.commit {
			t.Fatalf("the %s serves commit %q on /healthz (%v), want %s: %s", b.name, health.Commit, err, b.commit, answer.body)
		}
	}
	testwait.Eventually(t, "the "+b.name+"'s rate reading to ask for "+strings.Join(costRateReading, " and "), func() bool {
		calls := costCalls(b.record.all(since))
		return slices.Contains(calls, costRateReading[0]) && slices.Contains(calls, costRateReading[1])
	})
	testwait.Eventually(t, "the "+b.name+"'s architecture import pass at its start to run or be skipped", func() bool {
		return len(process.logLines(`msg="dispatch duty: leased pass `, "lease=architecture-import")) > 0
	})
	return process
}

// run is the build's whole run. A first process of the build stores the fixture through the
// server's own writers and the listener, and stops; a second process on the same database, whose
// start finds an enabled source no sync has read, then answers the steps the test compares.
func (b *costBuild) run(t *testing.T, bun, cli string) {
	t.Helper()
	if b.base && b.binary == "" {
		t.Fatal("the base's envoy-dispatch was not built, so this build would run this checkout's in its place")
	}
	_, natsURL := testnats.Start(t)
	setup := b.start(t, natsURL, true)
	listener := startRulesListener(t, natsURL)
	database, err := store.Open(testwait.Context(t), b.databaseURL)
	if err != nil {
		t.Fatalf("open the %s's database: %v", b.name, err)
	}
	t.Cleanup(database.Pool.Close)
	publisher, err := bus.Connect([]string{natsURL})
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	server := &rulesServer{
		process: setup, database: database, github: b.github, listener: listener, natsURL: natsURL,
		publisher: publisher, env: b.env, bun: bun, cli: cli,
	}
	b.record.during(costStepFixture, func() { b.fixture(t, server) })
	testwait.Eventually(t, "the "+b.name+"'s delivery intake to take every envelope of the fixture", func() bool {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && info.NumPending == 0 && info.NumAckPending == 0
	})
	setup.Terminate(t)
	setup.WaitExit(t, "SIGTERM")
	// The first process's import pass, where no lease kept it out, served the period its start
	// fell in; the second start's pass is then due, as on a database no process served.
	if _, err := database.Pool.Exec(testwait.Context(t), `delete from duty_passes where lease = $1 or lease like $1 || '/%'`, "architecture-import"); err != nil {
		t.Fatalf("clear the import's served periods: %v", err)
	}

	measured := b.start(t, natsURL, false)
	server.process = measured
	b.sync(t, server, costStepImport, costCommitBefore)
	b.read(t, measured, costStepProved, b.proved)
	b.read(t, measured, costStepNone, b.none)
	b.read(t, measured, costStepFirst, b.fifth)
	b.read(t, measured, costStepSecond, b.fifth)
	b.github.setMain(costCommitMoved, costChecksFile)
	b.sync(t, server, costStepMoved, costCommitMoved)
	b.ran = true
}

// fixture stores the build's fixture: rulesRepo's main and the check runs and workflow runs of each
// head; the project costProject, which imports rulesRepo's main, with the issue whose checks CI
// proves at the four recorded heads, whose workflow_run deliveries the harness posts to the
// server's listener, and the issue whose check CI proves at the fifth head; and the project
// costNoneProject with the issue whose check CI proves nothing, and a pass recorded of it.
func (b *costBuild) fixture(t *testing.T, server *rulesServer) {
	t.Helper()
	server.github.setMain(costCommitBefore, costChecksFile)
	for _, head := range costHeads {
		server.github.setRuns(rulesRepo, head.commit(), head.checkRuns()...)
		server.github.setWorkflowRuns(rulesRepo, head.commit(), head.workflowRuns()...)
	}
	server.project(t, costProject, rulesRepo)
	server.importFrom(t, costProject)
	b.proved = server.issue(t, costProject, "Checks CI proves at four heads", "",
		rulesCheckBlock("c-build", fmt.Sprintf("ci_check=%q ", costBuildJob), "The build job passes at the head.")+
			rulesCheckBlock("c-lint", fmt.Sprintf("ci_check=%q ", costLintJob), "The lint job passes at the head."))
	b.fifth = server.issue(t, costProject, "A check CI proves at a head no delivery recorded", "",
		rulesCheckBlock("c-build", fmt.Sprintf("ci_check=%q ", costBuildJob), "The build job passes at the head."))
	for _, head := range costHeads {
		issue := b.fifth
		if head.recorded {
			issue = b.proved
			for _, run := range head.workflowRuns() {
				pullRequest := 0
				if run.Event == "pull_request" {
					pullRequest = head.number
				}
				server.listener.postWorkflowRun(t, rulesRepo, head.commit(), pullRequest, "completed", run)
			}
		}
		server.openPullRequest(t, issue, rulesRepo, head.number, head.commit())
	}
	server.project(t, costNoneProject, "")
	b.none = server.issue(t, costNoneProject, "A check CI proves nothing of", "", rulesCheckBlock("c-docs", "", "The guide states the rule."))
	control := rulesNegativeControl
	if answer := server.postResult(t, rulesResultRoutes[0], b.none, "c-docs", "pass", costRecordedCommit, &control); answer.status != http.StatusCreated {
		t.Fatalf("record the pass of c-docs: %s", answer)
	}
}

// read sends the build's marked results request of issue as step: GET
// /api/v1/issues/{issue}/results under a user agent no other request of the process carries, and
// reads the db_calls of its request line, which the process writes once the handler has returned.
func (b *costBuild) read(t *testing.T, process *dispatchProcess, step, issue string) {
	t.Helper()
	userAgent := fmt.Sprintf("results-rules-cost/%s/%d", strings.ReplaceAll(b.name, " ", "-"), len(b.reads))
	header := asUser(dispatchTestLogin)
	header.Set("User-Agent", userAgent)
	var answer httpAnswer
	b.record.during(step, func() { answer = process.send(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", "", header) })
	if answer.status != http.StatusOK {
		t.Fatalf("%s of the %s answered %s", step, b.name, answer)
	}
	line := (&e2eServer{process: process}).requestLineOf(t, userAgent)
	calls, err := strconv.Atoi(line["db_calls"])
	if err != nil {
		t.Fatalf("the request line of %s of the %s holds db_calls %q: %v", step, b.name, line["db_calls"], err)
	}
	t.Logf("%s of the %s: GET /api/v1/issues/%s/results, db_calls=%d", step, b.name, issue, calls)
	b.reads[step] = costRead{issue: issue, body: string(answer.body), calls: calls}
}

// sync runs `dispatch architecture-sync` of costProject as step, and fails the test unless it
// synced commit.
func (b *costBuild) sync(t *testing.T, server *rulesServer, step, commit string) {
	t.Helper()
	b.record.during(step, func() { server.sync(t, costProject, commit) })
}

// requireRan fails the test unless each of builds reached its run's last step.
func requireRan(t *testing.T, builds ...*costBuild) {
	t.Helper()
	for _, b := range builds {
		if !b.ran {
			t.Fatalf("the %s's run did not reach its last step, so this step has nothing of it to read", b.name)
		}
	}
}

// The check c-read-cost-surface.
func TestResultsRulesCostNoRequestAndOneStatement(t *testing.T) {
	t.Parallel()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s names no Postgres server: this test runs envoy-dispatch on databases of its own there", storetest.DatabaseURLEnv)
	}
	bun, cli := e2eDispatchCLI(t)
	base, head := newCostBuild(t, "base's build", true), newCostBuild(t, "head's build", false)
	builds := []*costBuild{base, head}

	t.Run("envoy-dispatch builds from main at the pull request's base commit", func(t *testing.T) {
		base.commit, base.binary = baseDispatchBinary(t)
		t.Logf("the base's build is %s, from %s", base.binary, base.commit)
	})

	for _, b := range builds {
		t.Run("the "+b.name+" runs on a database of its own with the fixture, behind the six leases", func(t *testing.T) {
			b.run(t, bun, cli)
		})
	}

	t.Run("the head's db_calls are at most the base's plus 1 for the issue whose checks CI proves and the base's for the issue with none", func(t *testing.T) {
		requireRan(t, builds...)
		if base.proved != head.proved || base.fifth != head.fifth || base.none != head.none {
			t.Fatalf("the builds' fixtures hold other keys (%s, %s, %s against %s, %s, %s), so their marked requests differ",
				base.proved, base.fifth, base.none, head.proved, head.fifth, head.none)
		}
		for _, step := range []string{costStepProved, costStepNone, costStepSecond} {
			baseCalls, headCalls := base.reads[step].calls, head.reads[step].calls
			t.Logf("%s: db_calls %d at the base, %d at the head", step, baseCalls, headCalls)
			switch {
			case step == costStepNone && headCalls != baseCalls:
				t.Errorf("%s: the head's db_calls are %d, want the base's %d", step, headCalls, baseCalls)
			case step != costStepNone && headCalls > baseCalls+1:
				t.Errorf("%s: the head's db_calls are %d, want at most the base's %d plus 1", step, headCalls, baseCalls)
			}
		}
	})

	t.Run("each answer carries its checks' verdicts", func(t *testing.T) {
		requireRan(t, builds...)
		newest := costHeads[3]
		for _, b := range builds {
			t.Run(b.name, func(t *testing.T) {
				proved := b.reads[costStepProved].body
				build := rulesChecks(t, proved, "checks", "c-build")
				requireCI(t, build, "fail", "failure", newest.commit(), costDerived(newest.namedBuild()))
				lint := rulesChecks(t, proved, "checks", "c-lint")
				requireCI(t, lint, "pass", "success", newest.commit(), costDerived(newest.lint()))
				for _, at := range costHeads[:4] {
					verdict := "pass"
					if at.named == "failure" {
						verdict = "fail"
					}
					requireDerived(t, build, costDerived(at.namedBuild()), verdict, rulesActionsAppSlug)
					requireDerived(t, lint, costDerived(at.lint()), "pass", rulesActionsAppSlug)
				}
				fifth := costHeads[4]
				for _, step := range []string{costStepFirst, costStepSecond} {
					requireCI(t, rulesChecks(t, b.reads[step].body, "checks", "c-build"), "pass", "success", fifth.commit(), costDerived(fifth.namedBuild()))
				}
				docs := rulesChecks(t, b.reads[costStepNone].body, "checks", "c-docs")
				if docs.CI != nil || len(docs.Results) != 1 || docs.Results[0].Verdict != "pass" || docs.Results[0].NegativeControl != rulesNegativeControl {
					t.Errorf("check c-docs carries ci %+v and results %+v, want no ci and the one pass recorded, naming its negative control", docs.CI, docs.Results)
				}
			})
		}
	})

	t.Run("during each marked read the loopback GitHub records the same requests at the head as at the base: one check-run listing for each head, none for the issue with none, and no listing of workflow runs", func(t *testing.T) {
		requireRan(t, builds...)
		for _, step := range []string{costStepProved, costStepNone} {
			baseCalls, headCalls := costCalls(base.record.of(step)), costCalls(head.record.of(step))
			if !slices.Equal(baseCalls, headCalls) {
				t.Errorf("%s: the head's loopback GitHub answered %q, the base's %q", step, headCalls, baseCalls)
			}
		}
		for _, b := range builds {
			proved := b.record.of(costStepProved)
			for _, at := range costHeads[:4] {
				if listed := costCount(proved, costCheckRunsPath(at.commit())); listed != 1 {
					t.Errorf("%s: the %s listed the check runs of %s %d times, want once", costStepProved, b.name, at.commit(), listed)
				}
			}
			if listed := costPrefixed(proved, "/repos/"+rulesRepo+"/commits/"); listed != 4 {
				t.Errorf("%s: the %s made %d requests under /commits/, want the four check-run listings", costStepProved, b.name, listed)
			}
			if listed := costPrefixed(b.record.of(costStepNone), "/repos/"); listed != 0 {
				t.Errorf("%s: the %s asked a repository %d times, want none", costStepNone, b.name, listed)
			}
			if heads := costWorkflowRunListings(slices.Concat(proved, b.record.of(costStepNone))); len(heads) != 0 {
				t.Errorf("the %s listed the workflow runs of %q during the marked reads of the recorded heads and the issue with none, want none", b.name, heads)
			}
		}
	})

	t.Run("the fifth head, which no delivery recorded, takes one listing of its workflow runs at the head's first read and none at its second", func(t *testing.T) {
		requireRan(t, builds...)
		fifth := costHeads[4].commit()
		first, second := head.record.of(costStepFirst), head.record.of(costStepSecond)
		if heads := costWorkflowRunListings(first); !slices.Equal(heads, []string{fifth}) {
			t.Errorf("%s: the head listed the workflow runs of %q, want of %s once", costStepFirst, heads, fifth)
		}
		if heads := costWorkflowRunListings(second); len(heads) != 0 {
			t.Errorf("%s: the head listed the workflow runs of %q, want none: the first read stores what its listing gave", costStepSecond, heads)
		}
		for _, step := range []string{costStepFirst, costStepSecond} {
			var others []costRequest
			for _, request := range head.record.of(step) {
				if !strings.HasSuffix(request.path, "/actions/runs") {
					others = append(others, request)
				}
			}
			if baseCalls, headCalls := costCalls(base.record.of(step)), costCalls(others); !slices.Equal(baseCalls, headCalls) {
				t.Errorf("%s: besides its listing of workflow runs the head's loopback GitHub answered %q, the base's %q", step, headCalls, baseCalls)
			}
		}
		if heads := costWorkflowRunListings(slices.Concat(base.record.of(costStepFirst), base.record.of(costStepSecond))); len(heads) != 0 {
			t.Errorf("the base listed the workflow runs of %q, a route it does not know", heads)
		}
	})

	t.Run("the six leases hold to the end, and outside the test's steps each loopback GitHub answered only the rate reading's GET /app/installations and GET /app", func(t *testing.T) {
		for _, b := range builds {
			conn, err := pgx.Connect(testwait.Context(t), b.databaseURL)
			if err != nil {
				t.Fatalf("connect to the %s's database: %v", b.name, err)
			}
			for _, name := range rulesBackgroundLeases {
				if held, err := duty.LeaseHeld(testwait.Context(t), conn, name); err != nil || !held {
					t.Errorf("the %s's lease %s reads held %t (%v), want held by the test since before the build's first start", b.name, name, held, err)
				}
			}
			closing, cancel := context.WithTimeout(context.Background(), testwait.CleanupShare)
			_ = conn.Close(closing)
			cancel()
			for _, request := range b.record.of("") {
				if !slices.Contains(costRateReading, request.call()) {
					t.Errorf("the %s's loopback GitHub answered %s", b.name, request)
				}
			}
		}
	})

	t.Run("an import of a moved head whose .dispatch files did not change makes one listing of .dispatch, no listing of .dispatch/architecture and no blob read, and the base makes one listing", func(t *testing.T) {
		requireRan(t, builds...)
		moved := head.record.of(costStepMoved)
		if listed := costCount(moved, costTreePath(costCommitMoved, ".dispatch")); listed != 1 {
			t.Errorf("the head listed .dispatch at the moved head %d times, want once", listed)
		}
		if listed := costCount(moved, costTreePath(costCommitMoved, ".dispatch/architecture")); listed != 0 {
			t.Errorf("the head listed .dispatch/architecture at the moved head %d times, want never", listed)
		}
		if read := costPrefixed(moved, "/repos/"+rulesRepo+"/git/blobs/"); read != 0 {
			t.Errorf("the head read %d blobs at the moved head, want none", read)
		}
		trees := "/repos/" + rulesRepo + "/git/trees/"
		baseListings, headListings := costPrefixed(base.record.of(costStepMoved), trees), costPrefixed(moved, trees)
		if baseListings != 1 || headListings != baseListings {
			t.Errorf("the import of the moved head made %d listings at the head and %d at the base, want one at each", headListings, baseListings)
		}
	})

	t.Run("the test logs the db_calls counts and each loopback GitHub's record", func(t *testing.T) {
		for _, step := range []string{costStepProved, costStepNone, costStepFirst, costStepSecond} {
			t.Logf("%s: db_calls %d at the base, %d at the head", step, base.reads[step].calls, head.reads[step].calls)
		}
		for _, b := range builds {
			t.Logf("every request the %s's loopback GitHub answered, in order:\n%s", b.name, b.record)
		}
	})
}
