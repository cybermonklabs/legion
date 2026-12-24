//go:build e2e

package main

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

const (
	costProject       = "RCA"
	costBuildJob      = "build / test"
	costLintJob       = "lint / lint"
	costNamedWorkflow = ".github/workflows/ci.yaml"
	costOtherWorkflow = ".github/workflows/by-hand.yaml"
	costStarted       = "2026-12-03T09:00:00Z"
	costJobStarted    = "2026-12-03T09:01:00Z"
	costLaterStarted  = "2026-12-03T09:02:00Z"
)

var costChecksFile = fmt.Sprintf("app_id: 15368\nworkflows:\n  %s: %s\n", costBuildJob, costNamedWorkflow)

var (
	costCommitBefore   = costCommit(9001)
	costCommitMoved    = costCommit(9002)
	costRecordedCommit = costCommit(9003)
)

func costCommit(n int) string { return fmt.Sprintf("7388%036d", n) }

type costHead struct {
	number int
	named  string
}

var (
	costProvedHeads  = []costHead{{701, "success"}, {702, "success"}, {703, "success"}, {704, "failure"}}
	costFifth        = costHead{705, "success"}
	costSixth        = costHead{706, "success"}
	costSettingHeads = []costHead{{707, "success"}, {708, "success"}}
	costReadAt       = costProvedHeads[0]
)

func (h costHead) commit() string { return costCommit(h.number) }

func (h costHead) namedSuite() int64 { return int64(73880000 + 10*h.number + 1) }
func (h costHead) otherSuite() int64 { return int64(73880000 + 10*h.number + 2) }
func (h costHead) namedRunID() int64 { return int64(48800000 + 10*h.number + 1) }
func (h costHead) otherRunID() int64 { return int64(48800000 + 10*h.number + 2) }
func (h costHead) otherBuild() int64 { return int64(100*h.number + 1) }
func (h costHead) namedBuild() int64 { return int64(100*h.number + 2) }
func (h costHead) lint() int64       { return int64(100*h.number + 3) }
func (h costHead) laterLint() int64  { return int64(100*h.number + 4) }

func (h costHead) verdict() (answered, stored string) {
	if h.named == "failure" {
		return "fail", "no"
	}
	return "pass", "yes"
}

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

func (h costHead) checkRuns() []map[string]any {
	return []map[string]any{
		rulesSuiteRun(h.otherBuild(), costBuildJob, "success", h.otherSuite(), costJobStarted),
		rulesSuiteRun(h.namedBuild(), costBuildJob, h.named, h.namedSuite(), costJobStarted),
		rulesSuiteRun(h.lint(), costLintJob, "success", h.namedSuite(), costJobStarted),
		rulesSuiteRun(h.laterLint(), costLintJob, "success", h.namedSuite(), costLaterStarted),
	}
}

func (h costHead) runsOf(suite int64) []map[string]any {
	return slices.DeleteFunc(h.checkRuns(), func(run map[string]any) bool {
		return run["check_suite"].(map[string]any)["id"] != suite
	})
}

func costDerived(id int64) string { return "ci-run:" + strconv.FormatInt(id, 10) }

func costCheckBlock(id, name string) string {
	return rulesCheckBlock(id, fmt.Sprintf("ci_check=%q when=\"before_merge\" ", name), "The job passes at the head.")
}

// Each fixture head reads activation coverage, runs, suites, attempts, run
// placement and source time, statuses, abandoned repairs, and uncovered receipts.
const costRecordReadStatements = 9

// The event path reads the CI checks map once for all heads. Both modes read
// the serving switch, so that statement does not add to the event budget.
const costEventMapStatements = 1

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

var costHeadReads = []string{
	costStepProved, costStepNone, costStepProvedAt, costStepNoneAt, costStepSetting,
	costStepFifthFirst, costStepSixthFirst, costStepFifthSecond, costStepSixthSecond,
}

type costRequest struct {
	step, method, path string
	query              url.Values
}

func costRequestOf(step, served string) costRequest {
	method, target, _ := strings.Cut(served, " ")
	path, rawQuery, _ := strings.Cut(target, "?")
	query, _ := url.ParseQuery(rawQuery)
	return costRequest{step: step, method: method, path: path, query: query}
}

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

type costWindow struct {
	step     string
	from, to int
}

type costSteps struct {
	github  *rulesGitHub
	windows []costWindow
}

func (s *costSteps) during(step string, do func()) {
	from := len(s.github.served())
	do()
	s.windows = append(s.windows, costWindow{step: step, from: from, to: len(s.github.served())})
}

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

func costCalls(requests []costRequest) []string {
	calls := make([]string, len(requests))
	for i, request := range requests {
		calls[i] = request.call()
	}
	slices.Sort(calls)
	return calls
}

func costCount(requests []costRequest, path string) int {
	count := 0
	for _, request := range requests {
		if request.method == http.MethodGet && request.path == path {
			count++
		}
	}
	return count
}

func costPrefixed(requests []costRequest, prefix string) int {
	count := 0
	for _, request := range requests {
		if request.method == http.MethodGet && strings.HasPrefix(request.path, prefix) {
			count++
		}
	}
	return count
}

func costWorkflowRunListings(requests []costRequest) []string {
	var heads []string
	for _, request := range requests {
		if strings.HasSuffix(request.path, "/actions/runs") {
			heads = append(heads, request.query.Get("head_sha"))
		}
	}
	return heads
}

func costTreePath(commit, directory string) string {
	return "/repos/" + rulesRepo + "/git/trees/" + commit + ":" + directory
}

var costRateReading = []string{"GET /app", "GET /app/installations"}

type costRead struct {
	issue, body string
	calls       int
}

type costBuild struct {
	name                                string
	base                                bool
	dispatch, listener                  string
	server                              *rulesServer
	steps                               *costSteps
	proved, fifth, sixth, setting, none string
	reads                               map[string]costRead
	ran                                 bool
}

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

func (b *costBuild) restart(t *testing.T) {
	t.Helper()
	s := b.server
	testwait.Eventually(t, "the "+b.name+"'s delivery intake to take every envelope of the fixture", func() bool {
		info, err := s.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && info.NumPending == 0 && info.NumAckPending == 0
	})
	s.process.Terminate(t)
	s.process.WaitExit(t, "SIGTERM")
	if _, err := s.database.Pool.Exec(testwait.Context(t), `delete from duty_passes where lease = $1 or lease like $1 || '/%'`, "architecture-import"); err != nil {
		t.Fatalf("clear the import's served periods: %v", err)
	}
	since := len(s.github.served())
	env := maps.Clone(s.env)
	const importAtStart = "DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START"
	env[importAtStart] = "1"
	s.process = startDispatchProcessWith(t, s.database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: s.natsURL, SkipProvision: true, Env: env, Binary: b.dispatch, SigningKey: rulesSigningKey,
		ListedSettingsOnly: b.dispatch != "",
	})
	logOutputOnFailure(t, "the "+b.name+"'s second envoy-dispatch", s.process)
	s.process.waitHealthy(t)
	triggered := slices.ContainsFunc(s.process.Cmd.Env, func(entry string) bool { return strings.HasPrefix(entry, importAtStart+"=") })
	// A build that takes no import trigger, a release's production build, runs its first import
	// pass at a random moment of its first period, so only the rate reading can be waited for.
	want := "the " + b.name + "'s rate reading to ask for " + strings.Join(costRateReading, " and ")
	if triggered {
		want += " and the architecture import's pass at its start to be skipped"
	}
	testwait.Until(t, want, func() (string, bool) {
		var calls []string
		for _, served := range s.github.served()[since:] {
			calls = append(calls, costRequestOf("", served).call())
		}
		read := slices.Contains(calls, costRateReading[0]) && slices.Contains(calls, costRateReading[1])
		imported := slices.ContainsFunc(calls, func(call string) bool { return !slices.Contains(costRateReading, call) })
		skipped := s.process.logged(`msg="dispatch duty: leased pass skipped"`, "lease=architecture-import")
		return strings.Join(calls, ", "), read && (!triggered || skipped || imported)
	})
}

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

func (b *costBuild) deliverFifth(t *testing.T) {
	t.Helper()
	b.server.listener.postWorkflowRuns(t, rulesRepo, costFifth.commit(), costFifth.number, costFifth.namedWorkflowRun())
	b.requireStored(t, b.fifth, costFifth, "c-build", "yes", "success")
}

func (b *costBuild) deliverSixth(t *testing.T) {
	t.Helper()
	b.server.listener.postWholeHead(t, rulesRepo, costSixth.commit(), costSixth.number, costSixth.checkRuns(), costSixth.workflowRuns()...)
}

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
// request, for CI or anything else, and stays within the base's statement count
// after replacing the legacy rate checks with the map and evidence reads. Neither
// the settler nor CI delivery intake asks GitHub anything. Each answer carries
// its checks' verdicts at both builds; a head whose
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

	t.Run("the head stays within the measured statement budget", func(t *testing.T) {
		requireRan(t, builds...)
		for _, step := range []string{costStepNone, costStepNoneAt} {
			if baseCalls, headCalls := base.reads[step].calls, head.reads[step].calls; headCalls > baseCalls {
				t.Errorf("%s: the head's db_calls are %d, want at most the base's %d", step, headCalls, baseCalls)
			}
		}
		for _, row := range []struct {
			step                    string
			heads, legacyRateChecks int
		}{
			// The legacy read checks the rate limit for each listing. The first
			// marked read also checks it when minting the installation token.
			{costStepProved, len(costProvedHeads), len(costProvedHeads) + 1},
			{costStepProvedAt, len(costProvedHeads), len(costProvedHeads)},
			{costStepSetting, len(costSettingHeads), len(costSettingHeads)},
		} {
			baseCalls, headCalls := base.reads[row.step].calls, head.reads[row.step].calls
			if bound := baseCalls - row.legacyRateChecks + costEventMapStatements + row.heads*costRecordReadStatements; headCalls > bound {
				t.Errorf("%s: the head's db_calls are %d, want at most %d (base %d less %d legacy rate checks, plus %d map statement and %d statements for each of %d heads)",
					row.step, headCalls, bound, baseCalls, row.legacyRateChecks, costEventMapStatements, costRecordReadStatements, row.heads)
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

	t.Run("the fifth head reads unread (read_failed) in the results read, naming the workflow run its record lacks, until that workflow_run is delivered, then decides", func(t *testing.T) {
		requireRan(t, head)
		fifth := costFifth
		first := rulesChecks(t, head.reads[costStepFifthFirst].body, "checks", "c-build")
		requireCI(t, first, "unread", "read_failed", fifth.commit(), "")
		requireDetail(t, first, fmt.Sprintf("the record holds no workflow run of check suite %d, a GitHub Actions suite", fifth.namedSuite()))
		second := rulesChecks(t, head.reads[costStepFifthSecond].body, "checks", "c-build")
		requireCI(t, second, "pass", "success", fifth.commit(), costDerived(fifth.namedBuild()))
	})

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
