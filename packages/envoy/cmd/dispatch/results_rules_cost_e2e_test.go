//go:build e2e

package main

// The live proof of INFRA-7388's check c-read-cost-surface on this build, on the harness of
// results_rules_e2e_test.go: the base's envoy-dispatch and listener (rulesBaseBinaries) and this
// checkout's run in turn, each pair on a database and a NATS server of its own with the same
// fixture. Each head's CI reaches each build as GitHub's webhooks to its listener, whose copies on
// GitHub's lane this build's CI intake writes into Dispatch's CI record (ENVOY_GITHUB_CI_COPIES=on,
// startRulesListenerFrom). The test reads, for each step it runs, the requests that build's
// loopback GitHub answered while the step ran (costSteps) and the db_calls of each marked results
// request. The base's results read lists each head's check runs at GitHub; this build's reads
// Dispatch's CI record alone, so the test holds it to no GitHub request at all, and to the base's
// statements with one read of the record in place of each head's listing.
//
// From packages/envoy, with DISPATCH_TEST_DATABASE_URL naming a Postgres server and
// RESULTS_RULES_BASE_DISPATCH_BIN and RESULTS_RULES_BASE_LISTENER_BIN naming the base's builds:
//
//	go test -tags e2e -count=1 -run '^TestResultsRulesCostNoRequestAndOneStatement$' ./cmd/dispatch/

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The fixture's names. One project, which names no default repository; the issues whose checks CI
// proves name rulesRepo as their own, and the issue whose check CI proves nothing names none, so
// the result recorded of it asks GitHub nothing.
const (
	costProject  = "RCA"
	costBuildJob = "build / test"
	costLintJob  = "lint / lint"
	// costNamedWorkflow is the workflow the map names for costBuildJob; costOtherWorkflow, which
	// someone dispatched by hand, ran a job of the same name in a suite of its own at each head.
	costNamedWorkflow = ".github/workflows/ci.yaml"
	costOtherWorkflow = ".github/workflows/by-hand.yaml"
	costStarted       = "2026-12-03T09:00:00Z"
	costJobStarted    = "2026-12-03T09:01:00Z"
	costLaterStarted  = "2026-12-03T09:02:00Z"
)

// costChecksFile is rulesRepo's .dispatch/ci-checks.yaml at both commits main points at.
var costChecksFile = fmt.Sprintf("app_id: 15368\nworkflows:\n  %s: %s\n", costBuildJob, costNamedWorkflow)

// The commits main points at, before at the first sync and moved at the second, whose .dispatch
// is before's; and the commit the pass of the check CI proves nothing of is recorded at.
var (
	costCommitBefore   = costCommit(9001)
	costCommitMoved    = costCommit(9002)
	costRecordedCommit = costCommit(9003)
)

// costCommit is a commit id of the fixture whose last digits are n.
func costCommit(n int) string { return fmt.Sprintf("7388%036d", n) }

// costHead is one pull request head of the fixture, which is the head of pull request number. At
// each, costBuildJob ran in the suite of costNamedWorkflow, concluding named, and in the suite of
// costOtherWorkflow; the named run has the higher id, so the base's rule (the run of the highest
// id) and the map's workflow pick the same run. costLintJob ran twice in the first suite, as two
// jobs that started a minute apart and passed.
type costHead struct {
	number int
	named  string
}

// costProvedHeads are the heads of the four open pull requests of the issue whose checks CI proves,
// the newest failing costBuildJob, each delivered whole; costFifth is the open head whose record
// lacks the workflow run of its named suite until the test delivers it; costSixth is the final
// head of a merged pull request, whose record holds no row until the test delivers its webhooks;
// costSettingHeads are the two open heads of one issue whose records each hold their named suite
// alone, while GitHub lists the run of their other suite too: the base's read lists both suites'
// runs at GitHub, and this build's reads the record alone.
var (
	costProvedHeads  = []costHead{{701, "success"}, {702, "success"}, {703, "success"}, {704, "failure"}}
	costFifth        = costHead{705, "success"}
	costSixth        = costHead{706, "success"}
	costSettingHeads = []costHead{{707, "success"}, {708, "success"}}
	// costReadAt is the head of the first issue that its marked read at a commit names: not the
	// newest, which the read that names no commit answers about.
	costReadAt = costProvedHeads[0]
)

func (h costHead) commit() string { return costCommit(h.number) }

// The ids of the head's two suites, its two workflow runs and its four check runs.
func (h costHead) namedSuite() int64 { return int64(73880000 + 10*h.number + 1) }
func (h costHead) otherSuite() int64 { return int64(73880000 + 10*h.number + 2) }
func (h costHead) namedRunID() int64 { return int64(48800000 + 10*h.number + 1) }
func (h costHead) otherRunID() int64 { return int64(48800000 + 10*h.number + 2) }
func (h costHead) otherBuild() int64 { return int64(100*h.number + 1) }
func (h costHead) namedBuild() int64 { return int64(100*h.number + 2) }
func (h costHead) lint() int64       { return int64(100*h.number + 3) }
func (h costHead) laterLint() int64  { return int64(100*h.number + 4) }

// verdict is the verdict of costBuildJob at the head, as a results answer and as a stored check
// state name it.
func (h costHead) verdict() (answered, stored string) {
	if h.named == "failure" {
		return "fail", "no"
	}
	return "pass", "yes"
}

// workflowRuns are the head's two workflow runs, each at its first attempt: the named suite's
// (namedWorkflowRun), then the other suite's (otherWorkflowRun).
func (h costHead) workflowRuns() []rulesWorkflowRun {
	return []rulesWorkflowRun{
		{ID: h.namedRunID(), CheckSuiteID: h.namedSuite(), Path: costNamedWorkflow, Event: "pull_request", RunAttempt: 1,
			RunStartedAt: costStarted, Conclusion: h.named},
		{ID: h.otherRunID(), CheckSuiteID: h.otherSuite(), Path: costOtherWorkflow, Event: "workflow_dispatch", RunAttempt: 1,
			RunStartedAt: costStarted, Conclusion: "success"},
	}
}

func (h costHead) namedWorkflowRun() rulesWorkflowRun { return h.workflowRuns()[0] }
func (h costHead) otherWorkflowRun() rulesWorkflowRun { return h.workflowRuns()[1] }

// checkRuns are the head's check runs, the lowest id first.
func (h costHead) checkRuns() []map[string]any {
	return []map[string]any{
		rulesSuiteRun(h.otherBuild(), costBuildJob, "success", h.otherSuite(), costJobStarted),
		rulesSuiteRun(h.namedBuild(), costBuildJob, h.named, h.namedSuite(), costJobStarted),
		rulesSuiteRun(h.lint(), costLintJob, "success", h.namedSuite(), costJobStarted),
		rulesSuiteRun(h.laterLint(), costLintJob, "success", h.namedSuite(), costLaterStarted),
	}
}

// runsOf are the head's check runs in suite, the lowest id first.
func (h costHead) runsOf(suite int64) []map[string]any {
	return slices.DeleteFunc(h.checkRuns(), func(run map[string]any) bool {
		return run["check_suite"].(map[string]any)["id"] != suite
	})
}

// costDerived is the id of the result the read derives from check run id.
func costDerived(id int64) string { return "ci-run:" + strconv.FormatInt(id, 10) }

// costCheckBlock is check block id, before_merge, whose ci_check is name: the settler stores a
// state of a before_merge check alone.
func costCheckBlock(id, name string) string {
	return rulesCheckBlock(id, fmt.Sprintf("ci_check=%q when=\"before_merge\" ", name), "The job passes at the head.")
}

// costRecordReadStatements is how many statements cievents.Read sends for a head whose record
// holds check runs and check suites and no commit status: the CI lane's state (its latest control,
// activation and cover of the head), the head's runs, its suites, their workflow-run attempts, its
// runs' placements, its statuses and its given-up repairs. This build's results read reads the
// record of each head it reads once (readCIRecordAt), where the base's listed the head's check runs
// at GitHub.
const costRecordReadStatements = 7

// The steps whose requests each loopback GitHub records apart. The base's build runs the steps
// before costStepFifthFirst and costStepMoved; the steps of the fifth and sixth heads read what
// this build serves from Dispatch's CI record alone, where the base's answers from GitHub's
// listing, so only this build runs them.
const (
	costStepFixture        = "the fixture"
	costStepImport         = "the first dispatch architecture-sync"
	costStepSettle         = "the listener's webhooks and the settles they cause"
	costStepProved         = "the marked read of the issue whose checks CI proves at four heads"
	costStepNone           = "the marked read of the issue whose check CI proves nothing"
	costStepProvedAt       = "the marked read at one of its heads of the issue whose checks CI proves"
	costStepNoneAt         = "the marked read at the commit of its recorded pass of the issue whose check CI proves nothing"
	costStepSetting        = "the marked read of the issue of the two setting heads"
	costStepFifthFirst     = "the first marked read of the fifth head's issue"
	costStepSixthFirst     = "the first marked read of the sixth head's issue"
	costStepFifthDelivered = "the fifth head's withheld workflow_run and the settle it causes"
	costStepSixthDelivered = "the sixth head's webhooks, after its pull request merged"
	costStepFifthSecond    = "the second marked read of the fifth head's issue"
	costStepSixthSecond    = "the second marked read of the sixth head's issue"
	costStepMoved          = "the dispatch architecture-sync of the moved head"
)

// costHeadReads are the steps of the marked reads this build runs: the base's runs the first five.
var costHeadReads = []string{
	costStepProved, costStepNone, costStepProvedAt, costStepNoneAt, costStepSetting,
	costStepFifthFirst, costStepSixthFirst, costStepFifthSecond, costStepSixthSecond,
}

// costRequest is one request a loopback GitHub answered (rulesGitHub.served) and the step the test
// ran as it arrived, "" for none.
type costRequest struct {
	step, method, path string
	query              url.Values
}

// costRequestOf reads served, a request as rulesGitHub.served writes it.
func costRequestOf(step, served string) costRequest {
	method, target, _ := strings.Cut(served, " ")
	path, rawQuery, _ := strings.Cut(target, "?")
	query, _ := url.ParseQuery(rawQuery)
	return costRequest{step: step, method: method, path: path, query: query}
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

// costWindow is the requests of step: those the loopback GitHub's record holds from index from to
// index to.
type costWindow struct {
	step     string
	from, to int
}

// costSteps tells the requests a build's loopback GitHub answered apart by the step of the test
// that was running as each arrived. The steps run one after another, so each is one window of the
// record.
type costSteps struct {
	github  *rulesGitHub
	windows []costWindow
}

// during runs do as step.
func (s *costSteps) during(step string, do func()) {
	from := len(s.github.served())
	do()
	s.windows = append(s.windows, costWindow{step: step, from: from, to: len(s.github.served())})
}

// all is every request the loopback GitHub answered, each with its step.
func (s *costSteps) all() []costRequest {
	served := s.github.served()
	requests := make([]costRequest, len(served))
	for i, request := range served {
		requests[i] = costRequestOf("", request)
	}
	for _, window := range s.windows {
		for i := window.from; i < window.to; i++ {
			requests[i].step = window.step
		}
	}
	return requests
}

// of is the requests of step, or of no step where step is "".
func (s *costSteps) of(step string) []costRequest {
	var requests []costRequest
	for _, request := range s.all() {
		if request.step == step {
			requests = append(requests, request)
		}
	}
	return requests
}

func (s *costSteps) String() string {
	var text strings.Builder
	for _, request := range s.all() {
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

// costWorkflowRunListings is the head_sha of each listing of a head's workflow runs among requests.
func costWorkflowRunListings(requests []costRequest) []string {
	var heads []string
	for _, request := range requests {
		if strings.HasSuffix(request.path, "/actions/runs") {
			heads = append(heads, request.query.Get("head_sha"))
		}
	}
	return heads
}

// costTreePath is the path an import asks rulesRepo for to list directory at commit.
func costTreePath(commit, directory string) string {
	return "/repos/" + rulesRepo + "/git/trees/" + commit + ":" + directory
}

// costRateReading is the method and path of each request the rate reading makes at a process's
// start, with the App's own token: the only requests a loopback GitHub may answer outside the
// test's steps.
var costRateReading = []string{"GET /app", "GET /app/installations"}

// costRead is one marked read: the issue it read, the answer and the db_calls of its request line.
type costRead struct {
	issue, body string
	calls       int
}

// costBuild is one of the two builds, what it runs, and what the test read of its run.
type costBuild struct {
	name string
	// base says the build is the base's, which runs only the steps the base has.
	base bool
	// dispatch and listener are the build's binaries, "" for this checkout's.
	dispatch, listener string
	server             *rulesServer
	steps              *costSteps
	// proved, fifth, sixth, setting and none are the fixture's issues: the one whose checks CI
	// proves at the four heads of costProvedHeads, the one of costFifth, the one of costSixth, the
	// one of costSettingHeads, and the one whose check CI proves nothing.
	proved, fifth, sixth, setting, none string
	reads                               map[string]costRead
	// ran says the build's run reached its last step.
	ran bool
}

// run is the build's whole run. A first process of the build stores the fixture through the
// server's own writers and stops; a second process on the same database, whose start finds an
// enabled architecture source, then runs the steps the test compares.
func (b *costBuild) run(t *testing.T) {
	t.Helper()
	b.server = startRulesServerOn(t, b.dispatch, b.listener)
	b.steps = &costSteps{github: b.server.github}
	b.reads = map[string]costRead{}
	b.steps.during(costStepFixture, func() { b.fixture(t) })
	b.restart(t)
	b.steps.during(costStepImport, func() { b.server.sync(t, costProject, costCommitBefore) })
	b.steps.during(costStepSettle, func() { b.deliver(t) })
	b.read(t, costStepProved, b.proved, "")
	b.read(t, costStepNone, b.none, "")
	b.read(t, costStepProvedAt, b.proved, costReadAt.commit())
	b.read(t, costStepNoneAt, b.none, costRecordedCommit)
	b.read(t, costStepSetting, b.setting, "")
	if !b.base {
		b.read(t, costStepFifthFirst, b.fifth, "")
		b.read(t, costStepSixthFirst, b.sixth, "")
		b.steps.during(costStepFifthDelivered, func() { b.deliverFifth(t) })
		b.steps.during(costStepSixthDelivered, func() { b.deliverSixth(t) })
		b.read(t, costStepFifthSecond, b.fifth, "")
		b.read(t, costStepSixthSecond, b.sixth, "")
	}
	b.server.github.setMain(costCommitMoved, costChecksFile)
	b.steps.during(costStepMoved, func() { b.server.sync(t, costProject, costCommitMoved) })
	for _, name := range rulesBackgroundLeases {
		if held, err := duty.LeaseHeld(testwait.Context(t), b.server.database.Pool, name); err != nil || !held {
			t.Errorf("the %s's lease %s reads held %t (%v) at the run's end, want held by the test", b.name, name, held, err)
		}
	}
	b.ran = true
}

// fixture stores the build's fixture: rulesRepo's main and the check runs and workflow runs GitHub
// lists at each head, which the base's read lists and this build's never asks for; the project,
// which imports rulesRepo's main; the issues; the four open pull requests of the issue whose checks
// CI proves; the fifth head's open pull request; the sixth head's merged pull request; the two open
// pull requests of the setting heads' issue; and a pass recorded of the check CI proves nothing of.
func (b *costBuild) fixture(t *testing.T) {
	t.Helper()
	s := b.server
	s.github.setMain(costCommitBefore, costChecksFile)
	for _, head := range slices.Concat(costProvedHeads, []costHead{costFifth, costSixth}, costSettingHeads) {
		s.github.setRuns(rulesRepo, head.commit(), head.checkRuns()...)
		s.github.setWorkflowRuns(rulesRepo, head.commit(), head.workflowRuns()...)
	}
	s.project(t, costProject, "")
	s.importFrom(t, costProject)
	b.proved = s.issue(t, costProject, "Checks CI proves at four heads", rulesRepo,
		costCheckBlock("c-build", costBuildJob)+costCheckBlock("c-lint", costLintJob))
	b.fifth = s.issue(t, costProject, "A check whose record lacks a workflow run", rulesRepo, costCheckBlock("c-build", costBuildJob))
	b.sixth = s.issue(t, costProject, "Checks at a merged head delivered after the merge", rulesRepo,
		costCheckBlock("c-build", costBuildJob)+costCheckBlock("c-lint", costLintJob))
	b.none = s.issue(t, costProject, "A check CI proves nothing of", "", rulesCheckBlock("c-docs", "", "The guide states the rule."))
	b.setting = s.issue(t, costProject, "A check at two heads whose records hold one of the suites GitHub lists", rulesRepo,
		costCheckBlock("c-build", costBuildJob))
	for _, head := range costProvedHeads {
		s.openPullRequest(t, b.proved, rulesRepo, head.number, head.commit())
	}
	s.openPullRequest(t, b.fifth, rulesRepo, costFifth.number, costFifth.commit())
	s.mergedPullRequest(t, b.sixth, rulesRepo, costSixth.number, costSixth.commit())
	for _, head := range costSettingHeads {
		s.openPullRequest(t, b.setting, rulesRepo, head.number, head.commit())
	}
	control := rulesNegativeControl
	if answer := s.postResult(t, rulesResultRoutes[0], b.none, "c-docs", "pass", costRecordedCommit, &control); answer.status != http.StatusCreated {
		t.Fatalf("record the pass of c-docs: %s", answer)
	}
}

// restart stops the build's first process once its delivery intake has taken every envelope, and
// starts a second on the same database and NATS server with the architecture import's pass at its
// start, which the test's lease keeps out: a pass the lease did not keep out would import the
// enabled source then, and its requests would fall outside every step. It returns once the second
// process is healthy, its rate reading has made both its requests, and the import's pass at its
// start has been skipped, or has asked GitHub something.
func (b *costBuild) restart(t *testing.T) {
	t.Helper()
	s := b.server
	testwait.Eventually(t, "the "+b.name+"'s delivery intake to take every envelope of the fixture", func() bool {
		info, err := s.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && info.NumPending == 0 && info.NumAckPending == 0
	})
	s.process.Terminate(t)
	s.process.WaitExit(t, "SIGTERM")
	// A pass of the first process that no lease kept out served the period its start fell in, and
	// the second start's pass would then skip that period as served rather than import.
	if _, err := s.database.Pool.Exec(testwait.Context(t), `delete from duty_passes where lease = $1 or lease like $1 || '/%'`, "architecture-import"); err != nil {
		t.Fatalf("clear the import's served periods: %v", err)
	}
	since := len(s.github.served())
	env := maps.Clone(s.env)
	env["DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START"] = "1"
	s.process = startDispatchProcessWith(t, s.database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: s.natsURL, SkipProvision: true, Env: env, Binary: b.dispatch, SigningKey: rulesSigningKey,
	})
	logOutputOnFailure(t, "the "+b.name+"'s second envoy-dispatch", s.process)
	s.process.waitHealthy(t)
	testwait.Until(t, "the "+b.name+"'s rate reading to ask for "+strings.Join(costRateReading, " and ")+
		" and the architecture import's pass at its start to be skipped", func() (string, bool) {
		var calls []string
		for _, served := range s.github.served()[since:] {
			calls = append(calls, costRequestOf("", served).call())
		}
		read := slices.Contains(calls, costRateReading[0]) && slices.Contains(calls, costRateReading[1])
		imported := slices.ContainsFunc(calls, func(call string) bool { return !slices.Contains(costRateReading, call) })
		skipped := s.process.logged(`msg="dispatch duty: leased pass skipped"`, "lease=architecture-import")
		return strings.Join(calls, ", "), read && (skipped || imported)
	})
}

// deliver posts to the build's listener the CI webhooks of the open heads, each as GitHub delivers
// it, and waits for the settles they cause. Each proved head is delivered whole: its check runs,
// its two workflow runs, then its two suites completed (postWholeHead). The fifth head gets each of
// those but the workflow_run of its named suite, which deliverFifth posts later, so its record
// holds a GitHub Actions suite with no workflow run, a gap that touches costBuildJob. Each setting
// head gets its named suite alone: the suite's three runs, its workflow run and its completion;
// its other suite, whose run GitHub lists, is never delivered. The settles: the four heads' checks
// and the setting heads' stored with their verdicts and, at the head's build, with their cases,
// and the fifth head's check stored unknown (read_failed).
func (b *costBuild) deliver(t *testing.T) {
	t.Helper()
	listener := b.server.listener
	for _, head := range costProvedHeads {
		listener.postWholeHead(t, rulesRepo, head.commit(), head.number, head.checkRuns(), head.workflowRuns()...)
	}
	fifth := costFifth
	listener.postCheckRuns(t, rulesRepo, fifth.commit(), fifth.number, fifth.checkRuns()...)
	listener.postWorkflowRuns(t, rulesRepo, fifth.commit(), fifth.number, fifth.otherWorkflowRun())
	for _, suite := range rulesSuitesOf(fifth.checkRuns()) {
		listener.postCheckSuite(t, rulesRepo, fifth.commit(), fifth.number, suite)
	}
	for _, at := range costSettingHeads {
		listener.postWholeHead(t, rulesRepo, at.commit(), at.number, at.runsOf(at.namedSuite()), at.namedWorkflowRun())
	}
	for _, head := range costProvedHeads {
		_, stored := head.verdict()
		buildCase, lintCase := head.named, "success"
		if b.base {
			buildCase, lintCase = "", ""
		}
		b.requireStored(t, b.proved, head, "c-build", stored, buildCase)
		b.requireStored(t, b.proved, head, "c-lint", "yes", lintCase)
	}
	settingCase := "success"
	if b.base {
		settingCase = ""
	}
	for _, at := range costSettingHeads {
		b.requireStored(t, b.setting, at, "c-build", "yes", settingCase)
	}
	if b.base {
		return
	}
	b.requireStored(t, b.fifth, costFifth, "c-build", "unknown", "read_failed")
}

// deliverFifth posts the fifth head's withheld webhook, the workflow_run of its named suite, and
// waits for the settle it causes: the CI intake marks the head's check states owed as it applies
// the delivery, and the settler stores c-build yes (success).
func (b *costBuild) deliverFifth(t *testing.T) {
	t.Helper()
	b.server.listener.postWorkflowRuns(t, rulesRepo, costFifth.commit(), costFifth.number, costFifth.namedWorkflowRun())
	b.requireStored(t, b.fifth, costFifth, "c-build", "yes", "success")
}

// deliverSixth posts the sixth head's webhooks whole (postWholeHead), after its pull request
// merged, as GitHub's late or repeated delivery reaches Dispatch after a merge.
func (b *costBuild) deliverSixth(t *testing.T) {
	t.Helper()
	b.server.listener.postWholeHead(t, rulesRepo, costSixth.commit(), costSixth.number, costSixth.checkRuns(), costSixth.workflowRuns()...)
}

// requireStored waits for the build's stored check state of check of issue at head to read state,
// and ciCase where it is not "".
func (b *costBuild) requireStored(t *testing.T, issue string, head costHead, check, state, ciCase string) {
	t.Helper()
	want := state
	if ciCase != "" {
		want += " (" + ciCase + ")"
	}
	testwait.Until(t, fmt.Sprintf("the %s's stored state of %s of %s at %s to read %s", b.name, check, issue, head.commit(), want), func() (string, bool) {
		var stored, storedCase string
		err := b.server.database.Pool.QueryRow(testwait.Context(t), `
			select state, ci_case from check_states
			where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = $4`,
			issue, rulesRepo, head.commit(), check).Scan(&stored, &storedCase)
		return fmt.Sprintf("%s (%s), %v", stored, storedCase, err), err == nil && stored == state && (ciCase == "" || storedCase == ciCase)
	})
}

// read sends the build's marked results request of issue as step: GET
// /api/v1/issues/{issue}/results, at the commit at where at is not empty (?at=), under a user agent
// no other request of the process carries, and reads the db_calls of its request line, which the
// process writes once the handler has returned.
func (b *costBuild) read(t *testing.T, step, issue, at string) {
	t.Helper()
	userAgent := fmt.Sprintf("results-rules-cost/%s/%d", strings.ReplaceAll(b.name, " ", "-"), len(b.reads))
	header := asUser(dispatchTestLogin)
	header.Set("User-Agent", userAgent)
	target := "/api/v1/issues/" + issue + "/results"
	if at != "" {
		target += "?at=" + at
	}
	var answer httpAnswer
	b.steps.during(step, func() {
		answer = b.server.process.send(t, http.MethodGet, target, "", header)
	})
	if answer.status != http.StatusOK {
		t.Fatalf("%s of the %s answered %s", step, b.name, answer)
	}
	line := (&e2eServer{process: b.server.process}).requestLineOf(t, userAgent)
	calls, err := strconv.Atoi(line["db_calls"])
	if err != nil {
		t.Fatalf("the request line of %s of the %s holds db_calls %q: %v", step, b.name, line["db_calls"], err)
	}
	b.reads[step] = costRead{issue: issue, body: string(answer.body), calls: calls}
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

// The check c-read-cost-surface on this build, whose results read and check states settler read
// CI evidence from Dispatch's CI record alone: each marked read of this build sends GitHub no
// request, for CI or anything else, and makes the base's statements with one read of the record
// for each head it reads in place of that head's listing; no settle and no CI delivery's intake
// asks GitHub anything; each answer carries its checks' verdicts at both builds; a head whose
// record lacks a workflow run reads unread (read_failed), naming it, until its webhook arrives,
// and a merged pull request's final head reads unread while its record holds no row and decides
// once its webhooks are stored; and the architecture import makes the base's requests.
func TestResultsRulesCostNoRequestAndOneStatement(t *testing.T) {
	t.Parallel()
	baseDispatch, baseListener := rulesBaseBinaries(t)
	base := &costBuild{name: "base's build", base: true, dispatch: baseDispatch, listener: baseListener}
	head := &costBuild{name: "head's build"}
	builds := []*costBuild{base, head}

	for _, b := range builds {
		t.Run("the "+b.name+" runs on a database of its own with the fixture, behind the six leases", b.run)
	}

	// Each head the head's build reads adds one read of its record, costRecordReadStatements
	// statements, and the base's read sends none of them. A read at a commit (?at=) reads the
	// issue's heads as the read that names no commit does, so its bound is the same. The bound is
	// not an equality: the base's read also sends statements for each head that its build decides,
	// among them a read of the shared GitHub rate-limit ledger before each GitHub request
	// (githubapp's heldLimit), so the head's count is the bound less those. The base's whole-read
	// request of the setting heads (one statement, an update of ci_read_whole_sha) is code this build
	// deletes, so the setting read's bound takes it off. Mutants: readCIRecordAt reading each head's
	// record twice (the proved read sends 24 statements more, past the bound by all but the base's 4
	// ledger reads; fails); a statement for each name at each head (8 more; fails).
	t.Run("the head's db_calls are at most the base's for the issue with no CI check, and at most the base's plus one read of the record for each head read, less the base's whole-read request, for the issues whose checks CI proves, also at a commit", func(t *testing.T) {
		requireRan(t, builds...)
		for _, step := range []string{costStepNone, costStepNoneAt} {
			if baseCalls, headCalls := base.reads[step].calls, head.reads[step].calls; headCalls > baseCalls {
				t.Errorf("%s: the head's db_calls are %d, want at most the base's %d", step, headCalls, baseCalls)
			}
		}
		for _, row := range []struct {
			step                string
			heads, wholeRequest int
		}{
			{costStepProved, len(costProvedHeads), 0},
			{costStepProvedAt, len(costProvedHeads), 0},
			{costStepSetting, len(costSettingHeads), 1},
		} {
			baseCalls, headCalls := base.reads[row.step].calls, head.reads[row.step].calls
			if bound := baseCalls - row.wholeRequest + row.heads*costRecordReadStatements; headCalls > bound {
				t.Errorf("%s: the head's db_calls are %d, want at most the base's %d, less its %d whole-read request, plus %d for each of %d heads, %d",
					row.step, headCalls, baseCalls, row.wholeRequest, costRecordReadStatements, row.heads, bound)
			}
		}
	})

	t.Run("each answer carries its checks' verdicts", func(t *testing.T) {
		requireRan(t, builds...)
		newest := costProvedHeads[len(costProvedHeads)-1]
		for _, b := range builds {
			t.Run(b.name, func(t *testing.T) {
				proved := b.reads[costStepProved].body
				build := rulesChecks(t, proved, "checks", "c-build")
				requireCI(t, build, "fail", "failure", newest.commit(), costDerived(newest.namedBuild()))
				lint := rulesChecks(t, proved, "checks", "c-lint")
				requireCI(t, lint, "pass", "success", newest.commit(), costDerived(newest.laterLint()))
				for _, at := range costProvedHeads {
					verdict, _ := at.verdict()
					requireDerived(t, build, costDerived(at.namedBuild()), verdict, rulesActionsAppSlug)
					requireDerived(t, lint, costDerived(at.laterLint()), "pass", rulesActionsAppSlug)
				}
				provedAt := b.reads[costStepProvedAt].body
				buildAt := rulesChecks(t, provedAt, "checks", "c-build")
				requireCI(t, buildAt, "pass", "success", costReadAt.commit(), costDerived(costReadAt.namedBuild()))
				requireDerived(t, buildAt, costDerived(costReadAt.namedBuild()), "pass", rulesActionsAppSlug)
				lintAt := rulesChecks(t, provedAt, "checks", "c-lint")
				requireCI(t, lintAt, "pass", "success", costReadAt.commit(), costDerived(costReadAt.laterLint()))
				requireDerived(t, lintAt, costDerived(costReadAt.laterLint()), "pass", rulesActionsAppSlug)
				for _, step := range []string{costStepNone, costStepNoneAt} {
					docs := rulesChecks(t, b.reads[step].body, "checks", "c-docs")
					if docs.CI != nil || len(docs.Results) != 1 || docs.Results[0].Verdict != "pass" || docs.Results[0].NegativeControl != rulesNegativeControl {
						t.Errorf("%s: check c-docs carries ci %+v and results %+v, want no ci and the one pass recorded, naming its negative control", step, docs.CI, docs.Results)
					}
				}
			})
		}
	})

	// The results read takes each head's CI from Dispatch's record, so it asks GitHub nothing, at
	// an open head or a merged one, whole or not, with a record row or none, with a commit named or
	// none; the base's read asks nothing for the issue with no CI check either. Mutant: the
	// check-run listing of each head put back in the read (readCIRuns: each read of an issue with a
	// CI check asks for one listing at each head; fails).
	t.Run("during each marked read the head's loopback GitHub answers nothing, for CI or anything else, and the base's answers nothing for the issue with no CI check", func(t *testing.T) {
		requireRan(t, builds...)
		for _, step := range costHeadReads {
			if requests := head.steps.of(step); len(requests) != 0 {
				t.Errorf("%s: the head's loopback GitHub answered %v, want nothing", step, requests)
			}
		}
		for _, step := range []string{costStepNone, costStepNoneAt} {
			if requests := base.steps.of(step); len(requests) != 0 {
				t.Errorf("%s: the base's loopback GitHub answered %v, want nothing", step, requests)
			}
		}
	})

	t.Run("no marked read lists the workflow runs of any head", func(t *testing.T) {
		requireRan(t, builds...)
		for _, b := range builds {
			for _, step := range costHeadReads {
				if heads := costWorkflowRunListings(b.steps.of(step)); len(heads) != 0 {
					t.Errorf("%s: the %s listed the workflow runs of %q", step, b.name, heads)
				}
			}
		}
	})

	// The record holds the fifth head's named suite completed with no workflow run, a gap of that
	// suite, which touches costBuildJob, until the withheld workflow_run arrives; the CI intake then
	// marks the head's check states owed, and the settler stores yes (success) (deliverFifth).
	// Mutants: the gap left out of the selection (the first read passes; fails); the owed mark left
	// out of the intake (the stored state stays unknown; the run fails at deliverFifth).
	t.Run("the fifth head reads unread (read_failed) in the results read, naming the workflow run its record lacks, until that workflow_run is delivered, then decides", func(t *testing.T) {
		requireRan(t, head)
		fifth := costFifth
		first := rulesChecks(t, head.reads[costStepFifthFirst].body, "checks", "c-build")
		requireCI(t, first, "unread", "read_failed", fifth.commit(), "")
		requireDetail(t, first, fmt.Sprintf("the record holds no workflow run of check suite %d, a GitHub Actions suite", fifth.namedSuite()))
		second := rulesChecks(t, head.reads[costStepFifthSecond].body, "checks", "c-build")
		requireCI(t, second, "pass", "success", fifth.commit(), costDerived(fifth.namedBuild()))
	})

	// The record keeps every head, open or merged, so a merged pull request's final head is served
	// from it once its webhooks are stored, and a head with no row reads unread at every name.
	// Mutants: a GitHub listing where the record holds no row of a head (the first read decides
	// c-lint, and the marked reads' subtest fails); the record read at open heads alone (the second
	// read reads unread; fails).
	t.Run("the sixth head, a merged pull request's final head, reads both its checks unread (read_failed) while its record holds no row, and decides both once its webhooks are stored", func(t *testing.T) {
		requireRan(t, head)
		sixth := costSixth
		first := head.reads[costStepSixthFirst].body
		for _, id := range []string{"c-build", "c-lint"} {
			check := rulesChecks(t, first, "checks", id)
			requireCI(t, check, "unread", "read_failed", sixth.commit(), "")
			requireDetail(t, check, "the record holds no row of the head")
		}
		second := head.reads[costStepSixthSecond].body
		requireCI(t, rulesChecks(t, second, "checks", "c-build"), "pass", "success", sixth.commit(), costDerived(sixth.namedBuild()))
		requireCI(t, rulesChecks(t, second, "checks", "c-lint"), "pass", "success", sixth.commit(), costDerived(sixth.laterLint()))
	})

	t.Run("no settle, of any head before a late webhook or after it, and no CI intake of a webhook makes a GitHub request", func(t *testing.T) {
		requireRan(t, head)
		for _, step := range []string{costStepSettle, costStepFifthDelivered, costStepSixthDelivered} {
			if requests := head.steps.of(step); len(requests) != 0 {
				t.Errorf("%s: the head's loopback GitHub answered %v, want nothing", step, requests)
			}
		}
	})

	t.Run("outside the test's steps each loopback GitHub answered only the rate reading's GET /app and GET /app/installations", func(t *testing.T) {
		requireRan(t, builds...)
		for _, b := range builds {
			for _, request := range b.steps.of("") {
				if !slices.Contains(costRateReading, request.call()) {
					t.Errorf("the %s's loopback GitHub answered %s", b.name, request)
				}
			}
		}
	})

	t.Run("the head's first import reads the repository once for its default branch and the map file's blob once; its import of the moved head makes the base's requests there, with one listing of .dispatch in place of the listing of .dispatch/architecture, and no read of the repository and no blob read", func(t *testing.T) {
		requireRan(t, builds...)
		first := head.steps.of(costStepImport)
		if read := costCount(first, "/repos/"+rulesRepo); read != 1 {
			t.Errorf("%s: the head read the repository %d times, want once for its default branch", costStepImport, read)
		}
		if read := costPrefixed(first, "/repos/"+rulesRepo+"/git/blobs/"); read != 1 {
			t.Errorf("%s: the head read %d blobs, want the map file's once", costStepImport, read)
		}
		baseListing, headListing := "GET "+costTreePath(costCommitMoved, ".dispatch/architecture"), "GET "+costTreePath(costCommitMoved, ".dispatch")
		var want []string
		for _, call := range costCalls(base.steps.of(costStepMoved)) {
			if call == baseListing {
				call = headListing
			}
			want = append(want, call)
		}
		slices.Sort(want)
		if !slices.Contains(want, headListing) {
			t.Errorf("%s: the base's loopback GitHub answered %q, which holds no %s", costStepMoved, want, baseListing)
		}
		if got := costCalls(head.steps.of(costStepMoved)); !slices.Equal(got, want) {
			t.Errorf("%s: the head's loopback GitHub answered %q, want %q", costStepMoved, got, want)
		}
	})

	t.Run("the test logs the db_calls counts and each loopback GitHub's record", func(t *testing.T) {
		for _, step := range []string{costStepProved, costStepNone, costStepProvedAt, costStepNoneAt, costStepSetting} {
			t.Logf("%s: db_calls %d at the base, %d at the head", step, base.reads[step].calls, head.reads[step].calls)
		}
		for _, step := range []string{costStepFifthFirst, costStepSixthFirst, costStepFifthSecond, costStepSixthSecond} {
			t.Logf("%s: db_calls %d at the head", step, head.reads[step].calls)
		}
		for _, b := range builds {
			if b.steps != nil {
				t.Logf("every request the %s's loopback GitHub answered, in order:\n%s", b.name, b.steps)
			}
		}
	})
}
