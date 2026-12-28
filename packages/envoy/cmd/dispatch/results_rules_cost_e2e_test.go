//go:build e2e && testhooks

package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	costProject  = "RCA"
	costBuildJob = "build / test"
	costLintJob  = "lint / lint"

	costNamedWorkflow = ".github/workflows/ci.yaml"
	costOtherWorkflow = ".github/workflows/by-hand.yaml"
	costStarted       = "2026-12-03T09:00:00Z"
	costJobStarted    = "2026-12-03T09:01:00Z"
	costLaterStarted  = "2026-12-03T09:02:00Z"
)

var costChecksFile = fmt.Sprintf("app_id: 15368\napps:\n  CodeQL: 57789\nworkflows:\n  %s: %s\n", costBuildJob, costNamedWorkflow)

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
	costFallback     = costHead{709, "skipped"}
	costUnmarked     = []costHead{{710, "skipped"}, {711, "skipped"}}
	costSettingHeads = []costHead{{707, "success"}, {708, "success"}}

	costReadAt = costProvedHeads[0]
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
	if h == costFallback || slices.Contains(costUnmarked, h) {
		return []rulesWorkflowRun{{ID: h.namedRunID(), CheckSuiteID: h.namedSuite(), Path: costNamedWorkflow,
			Event: "pull_request", RunAttempt: 1, RunStartedAt: costStarted, Conclusion: "success"}}
	}
	return []rulesWorkflowRun{
		{ID: h.namedRunID(), CheckSuiteID: h.namedSuite(), Path: costNamedWorkflow, Event: "pull_request", RunAttempt: 1,
			RunStartedAt: costStarted, Conclusion: h.named},
		{ID: h.otherRunID(), CheckSuiteID: h.otherSuite(), Path: costOtherWorkflow, Event: "workflow_dispatch", RunAttempt: 1,
			RunStartedAt: costStarted, Conclusion: "success"},
	}
}

func (h costHead) checkRuns() []map[string]any {
	if slices.Contains(costUnmarked, h) {
		codeql := rulesSuiteRun(h.namedBuild(), "CodeQL", "skipped", h.otherSuite(), costJobStarted)
		codeql["app"] = map[string]any{"id": 57789, "slug": "github-advanced-security"}
		return []map[string]any{codeql, rulesSuiteRun(h.lint(), costLintJob, "success", h.namedSuite(), costJobStarted)}
	}
	if h == costFallback {
		return []map[string]any{
			rulesSuiteRun(h.namedBuild(), costBuildJob, "skipped", h.namedSuite(), costJobStarted),
			rulesSuiteRun(h.lint(), costLintJob, "success", h.namedSuite(), costJobStarted),
		}
	}
	return []map[string]any{
		rulesSuiteRun(h.otherBuild(), costBuildJob, "success", h.otherSuite(), costJobStarted),
		rulesSuiteRun(h.namedBuild(), costBuildJob, h.named, h.namedSuite(), costJobStarted),
		rulesSuiteRun(h.lint(), costLintJob, "success", h.namedSuite(), costJobStarted),
		rulesSuiteRun(h.laterLint(), costLintJob, "success", h.namedSuite(), costLaterStarted),
	}
}

func costDerived(id int64) string { return "ci-run:" + strconv.FormatInt(id, 10) }

func costCheckBlock(id, name string) string {
	return rulesCheckBlock(id, fmt.Sprintf("ci_check=%q when=\"before_merge\" ", name), "The job passes at the head.")
}

const (
	costStepFixture         = "the fixture"
	costStepImport          = "the first dispatch architecture-sync"
	costStepSettle          = "the listener's webhooks and the settles they cause"
	costStepProved          = "the marked read of the issue whose checks CI proves at four heads"
	costStepNone            = "the marked read of the issue whose check CI proves nothing"
	costStepFallback        = "the marked read with a loaded matching fallback supersession marker"
	costStepUnmarkedOne     = "the marked read with one unmarked canonical-CodeQL skipped fallback"
	costStepUnmarkedMany    = "the marked read with three unmarked canonical-CodeQL skipped fallbacks"
	costStepProvedAt        = "the marked read at one of its heads of the issue whose checks CI proves"
	costStepNoneAt          = "the marked read at the commit of its recorded pass of the issue whose check CI proves nothing"
	costStepSetting         = "the marked writer's read of the issue of the two setting heads"
	costStepFifthFirst      = "the first marked read of the fifth head's issue"
	costStepSixthFirst      = "the first marked read of the sixth head's issue"
	costStepPass            = "the one CI reconcile pass the test released"
	costStepSettleAfterPass = "the settle of the fifth head after the pass"
	costStepFifthSecond     = "the second marked read of the fifth head's issue"
	costStepSixthSecond     = "the second marked read of the sixth head's issue"
	costStepMoved           = "the dispatch architecture-sync of the moved head"
)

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

func costCheckRunsPath(commit string) string {
	return "/repos/" + rulesRepo + "/commits/" + commit + "/check-runs"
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
	name string

	base bool

	dispatch, listener string
	server             *rulesServer
	steps              *costSteps

	proved, fifth, sixth, setting, none string
	fallback, fallbackResult            string
	unmarked                            []string
	reads                               map[string]costRead

	settingAsked []string

	ran bool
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
	b.read(t, costStepFallback, b.fallback, "")
	b.read(t, costStepUnmarkedOne, b.unmarked[0], "")
	b.read(t, costStepUnmarkedMany, b.unmarked[1], "")
	if !b.base {
		if asked := b.wholeRead(t, costFallback); asked != "" {
			t.Errorf("the loaded-marker read requested a whole read of %s, want none", asked)
		}
	}
	b.stampSetting(t)
	b.read(t, costStepSetting, b.setting, "")
	if !b.base {
		for _, at := range costSettingHeads {
			b.settingAsked = append(b.settingAsked, b.wholeRead(t, at))
		}
		b.read(t, costStepFifthFirst, b.fifth, "")
		b.read(t, costStepSixthFirst, b.sixth, "")
		b.steps.during(costStepPass, func() { b.server.reconcileOnce(t) })
		b.steps.during(costStepSettleAfterPass, func() {
			b.requireStored(t, b.fifth, costFifth, "c-build", "yes", "success")
		})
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
	for _, head := range slices.Concat(costProvedHeads, []costHead{costFifth, costSixth, costFallback}, costUnmarked, costSettingHeads) {
		s.github.setRuns(rulesRepo, head.commit(), head.checkRuns()...)
		s.github.setWorkflowRuns(rulesRepo, head.commit(), head.workflowRuns()...)
	}
	s.project(t, costProject, "")
	s.importFrom(t, costProject)
	b.proved = s.issue(t, costProject, "Checks CI proves at four heads", rulesRepo,
		costCheckBlock("c-build", costBuildJob)+costCheckBlock("c-lint", costLintJob))
	b.fifth = s.issue(t, costProject, "A check whose record lacks a suite", rulesRepo, costCheckBlock("c-build", costBuildJob))
	b.sixth = s.issue(t, costProject, "Checks at a merged head no delivery recorded", rulesRepo,
		costCheckBlock("c-build", costBuildJob)+costCheckBlock("c-lint", costLintJob))
	b.none = s.issue(t, costProject, "A check CI proves nothing of", "", rulesCheckBlock("c-docs", "", "The guide states the rule."))
	b.setting = s.issue(t, costProject, "A check at two heads whose records hold one of the suites GitHub lists", rulesRepo,
		costCheckBlock("c-build", costBuildJob))
	b.fallback = s.issue(t, costProject, "A skipped job whose fallback has a loaded supersession marker", rulesRepo,
		costCheckBlock("c-build", costBuildJob))
	s.openPullRequest(t, b.fallback, rulesRepo, costFallback.number, costFallback.commit())
	if err := s.database.Pool.QueryRow(testwait.Context(t), `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
			check_sha256, role, commit_sha, commit_repo, verdict, negative_control, actor,
			ci_absent, ci_superseded, ci_superseding_run_id)
		select $1, $1, d.artifact_id, d.block_id, d.changed_version, d.text_sha256, 'tester', $2, $3,
			'pass', $4, '{"kind":"user","id":"alice"}'::jsonb, true, 2, $5
		from document_blocks d join artifacts a on a.id = d.artifact_id
		where a.issue_key = $1 and a.name = 'verification.md' and d.block_id = 'c-build'
		returning id::text`, b.fallback, costFallback.commit(), rulesRepo, rulesNegativeControl,
		costFallback.namedBuild()+1000000).Scan(&b.fallbackResult); err != nil {
		t.Fatalf("seed the matching fallback and loaded failure marker: %v", err)
	}
	for index, head := range costUnmarked {
		var checks strings.Builder
		for block := 1; block <= 1+2*index; block++ {
			checks.WriteString(costCheckBlock(fmt.Sprintf("c-codeql-%d", block), "CodeQL"))
		}
		issue := s.issue(t, costProject, "Unmarked canonical-CodeQL skipped fallbacks", rulesRepo, checks.String())
		b.unmarked = append(b.unmarked, issue)
		s.openPullRequest(t, issue, rulesRepo, head.number, head.commit())
		if _, err := s.database.Pool.Exec(testwait.Context(t), `
			insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
				check_sha256, role, commit_sha, commit_repo, verdict, negative_control, actor, ci_absent)
			select $1, $1, d.artifact_id, d.block_id, d.changed_version, d.text_sha256, 'tester', $2, $3,
				'pass', $4, '{"kind":"user","id":"alice"}'::jsonb, true
			from document_blocks d join artifacts a on a.id = d.artifact_id
			where a.issue_key = $1 and a.name = 'verification.md' and d.block_id like 'c-codeql-%'`,
			issue, head.commit(), rulesRepo, rulesNegativeControl); err != nil {
			t.Fatalf("seed unmarked configured-App fallback rows: %v", err)
		}
	}
	for _, head := range costProvedHeads {
		s.openPullRequest(t, b.proved, rulesRepo, head.number, head.commit())
	}
	s.openPullRequestAt(t, b.fifth, rulesRepo, costFifth.number, costFifth.commit(), time.Now().Add(-2*cireconcile.UnreadGrace))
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
	for _, head := range slices.Concat(costProvedHeads, []costHead{costFifth, costFallback}, costUnmarked, costSettingHeads) {
		setting := slices.Contains(costSettingHeads, head)
		for _, run := range head.workflowRuns() {
			if head == costFifth && run.CheckSuiteID == head.namedSuite() || setting && run.CheckSuiteID == head.otherSuite() {
				continue
			}
			listener.postWorkflowRun(t, rulesRepo, head.commit(), head.number, "completed", run)
		}
		for _, run := range head.checkRuns() {
			if setting && run["id"] == head.otherBuild() {
				continue
			}
			listener.postCheckRun(t, rulesRepo, head.commit(), head.number, "completed", run)
		}
	}
	for _, head := range append([]costHead{costFallback}, costUnmarked...) {
		listener.postCheckSuites(t, rulesRepo, head.commit(), head.number, head.checkRuns()...)
	}
	records := ciStateBucket(t, b.server.natsURL)
	for _, head := range append([]costHead{costFallback}, costUnmarked...) {
		testwait.Until(t, "the skipped job's listener record to hold the complete fixture runs and workflow", func() (string, bool) {
			state, found := attemptsRecord(t, records, head.number, head.commit())
			buildName := costBuildJob
			if head != costFallback {
				buildName = "CodeQL"
			}
			build, buildHeld := attemptsRecordedRun(state, buildName, head.namedBuild())
			lint, lintHeld := attemptsRecordedRun(state, costLintJob, head.lint())
			suite := state.SuiteFacts[strconv.FormatInt(head.namedSuite(), 10)]
			complete := found && buildHeld && lintHeld && build.Conclusion == "skipped" && lint.Conclusion == "success" &&
				suite.Known() && suite.Path == costNamedWorkflow && suite.Event == "pull_request" &&
				state.SettledEmitted && state.Claim == nil
			return fmt.Sprintf("head=%d found=%t build=%t lint=%t suite=%+v claim=%+v", head.number, found, buildHeld, lintHeld, suite, state.Claim), complete
		})
		key := cistore.Key(rulesOwner, rulesName, strconv.Itoa(head.number), head.commit())
		testwait.Until(t, "the complete fallback fixture record to carry its verified settlement", func() (string, bool) {
			entry, err := records.Get(key)
			if err != nil {
				t.Fatal(err)
			}
			var state cistore.State
			if err := json.Unmarshal(entry.Value(), &state); err != nil {
				t.Fatal(err)
			}
			state.RunsWhole = true
			state.SettledHash = state.Hash()
			body, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			_, err = records.Update(key, body, entry.Revision())
			return fmt.Sprint(err), err == nil
		})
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
	testwait.Until(t, "the settler to ask the CI reconcile for a whole read of the fifth head", func() (string, bool) {
		var asked *string
		err := b.server.database.Pool.QueryRow(testwait.Context(t),
			`select ci_read_whole_sha from pull_request_heads where repo = $1 and number = $2`, rulesRepo, costFifth.number).Scan(&asked)
		if err != nil || asked == nil {
			return fmt.Sprintf("no request (%v)", err), false
		}
		return *asked, *asked == costFifth.commit()
	})
}

func (b *costBuild) stampSetting(t *testing.T) {
	t.Helper()
	pool := b.server.database.Pool
	for _, at := range costSettingHeads {
		if err := cireconcile.StampCarriedForTest(testwait.Context(t), pool, rulesRepo, at.number, at.commit(), time.Now(), time.Hour); err != nil {
			t.Fatalf("stamp the %s's setting head %s#%d through the CI reconcile's write: %v", b.name, rulesRepo, at.number, err)
		}
		var stamped bool
		if err := pool.QueryRow(testwait.Context(t), `
			select ci_read_sha is not distinct from head_sha and ci_read_version is not distinct from ci_head_version
			  and coalesce(ci_read_version, 0) > 0
			from pull_request_heads where repo = $1 and number = $2 and head_sha = $3`, rulesRepo, at.number, at.commit()).Scan(&stamped); err != nil || !stamped {
			t.Fatalf("the %s's setting head %s#%d reads stamped %t (%v) before its issue's marked read, want stamped at its head", b.name, rulesRepo, at.number, stamped, err)
		}
		if b.base {
			continue
		}
		if asked := b.wholeRead(t, at); asked != "" {
			t.Fatalf("the settler asked the CI reconcile for a whole read of the setting head %s at %s, want none before its issue's marked read", at.commit(), asked)
		}
	}
}

func (b *costBuild) wholeRead(t *testing.T, head costHead) string {
	t.Helper()
	var asked *string
	if err := b.server.database.Pool.QueryRow(testwait.Context(t),
		`select ci_read_whole_sha from pull_request_heads where repo = $1 and number = $2`, rulesRepo, head.number).Scan(&asked); err != nil {
		t.Fatalf("read the whole-read request of %s#%d: %v", rulesRepo, head.number, err)
	}
	if asked == nil {
		return ""
	}
	return *asked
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

// The check c-read-cost-surface.
func TestResultsRulesCostNoRequestAndOneStatement(t *testing.T) {
	t.Parallel()
	baseDispatch, baseListener := rulesBaseBinaries(t)
	base := &costBuild{name: "base's build", base: true, dispatch: baseDispatch, listener: baseListener}
	head := &costBuild{name: "head's build"}
	builds := []*costBuild{base, head}

	for _, b := range builds {
		t.Run("the "+b.name+" runs on a database of its own with the fixture, behind the six leases", b.run)
	}

	t.Run("the head's db_calls are at most the base's plus 1 for the issue whose checks CI proves and at most the base's for the issue with none, also at a commit", func(t *testing.T) {
		requireRan(t, builds...)
		for _, bound := range []struct {
			step string
			more int
		}{{costStepProved, 1}, {costStepProvedAt, 1}, {costStepNone, 0}, {costStepNoneAt, 0}, {costStepFallback, 1}, {costStepUnmarkedOne, 1}, {costStepUnmarkedMany, 1}} {
			if baseCalls, headCalls := base.reads[bound.step].calls, head.reads[bound.step].calls; headCalls > baseCalls+bound.more {
				t.Errorf("%s: the head's db_calls are %d, want at most the base's %d plus %d", bound.step, headCalls, baseCalls, bound.more)
			}
		}
	})

	t.Run("the head's marked writer's read of an issue whose two open pull requests' current heads, each stamped by the CI reconcile, each list a suite their records lack makes at most one database operation more than the base's read of the same heads, and sets ci_read_whole_sha on both heads in one statement", func(t *testing.T) {
		requireRan(t, builds...)
		for index, at := range costSettingHeads {
			if asked := head.settingAsked[index]; asked != at.commit() {
				t.Errorf("%s: the head's whole-read request of %s#%d reads %q after the read, want %s", costStepSetting, rulesRepo, at.number, asked, at.commit())
			}
		}
		if baseCalls, headCalls := base.reads[costStepSetting].calls, head.reads[costStepSetting].calls; headCalls > baseCalls+1 {
			t.Errorf("%s: the head's db_calls are %d, want at most the base's %d plus 1", costStepSetting, headCalls, baseCalls)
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

	t.Run("both builds load the matching fixture result and the head's loaded marker vetoes fallback without a verdict", func(t *testing.T) {
		requireRan(t, builds...)
		for _, b := range builds {
			check := rulesChecks(t, b.reads[costStepFallback].body, "checks", "c-build")
			if !slices.ContainsFunc(check.Results, func(result rulesResult) bool {
				return result.ID == b.fallbackResult && result.Verdict == "pass" && result.NegativeControl == rulesNegativeControl
			}) {
				t.Errorf("the %s did not load its matching fallback result %s: %+v", b.name, b.fallbackResult, check.Results)
			}
			if !b.base {
				if check.CI == nil || check.CI.State != "unread" || check.CI.Commit != costFallback.commit() || check.CI.Result != "" {
					t.Errorf("the loaded marker created a verdict or failed to veto fallback: %+v", check.CI)
				}
				requireDetail(t, check, "superseded the agent's result")
				if state, found := rulesSubjectState(check, costFallback.commit()); !found || state.Answer != "unknown" {
					t.Errorf("the loaded marker's subject reads %+v (found %t), want unknown", state, found)
				}
			}
		}
	})

	t.Run("canonical configured-App skipped fallbacks count without markers at one and several checks", func(t *testing.T) {
		requireRan(t, builds...)
		for index, step := range []string{costStepUnmarkedOne, costStepUnmarkedMany} {
			for block := 1; block <= 1+2*index; block++ {
				check := rulesChecks(t, head.reads[step].body, "checks", fmt.Sprintf("c-codeql-%d", block))
				if check.CI != nil {
					t.Errorf("%s: skipped job created CI verdict %+v", step, check.CI)
				}
				if state, found := rulesSubjectState(check, costUnmarked[index].commit()); !found || state.Answer != "yes" {
					t.Errorf("%s: fallback standing %+v (found %t), want yes", step, state, found)
				}
			}
		}
	})

	t.Run("during each marked read the loopback GitHub records the same requests at the head as at the base: one check-run listing for each head and none for the issue with none", func(t *testing.T) {
		requireRan(t, builds...)
		for _, step := range []string{costStepProved, costStepNone, costStepProvedAt, costStepNoneAt, costStepSetting, costStepFallback, costStepUnmarkedOne, costStepUnmarkedMany} {
			if baseCalls, headCalls := costCalls(base.steps.of(step)), costCalls(head.steps.of(step)); !slices.Equal(baseCalls, headCalls) {
				t.Errorf("%s: the head's loopback GitHub answered %q, the base's %q", step, headCalls, baseCalls)
			}
		}
		for _, b := range builds {
			for _, step := range []string{costStepProved, costStepProvedAt} {
				proved := b.steps.of(step)
				for _, at := range costProvedHeads {
					if listed := costCount(proved, costCheckRunsPath(at.commit())); listed != 1 {
						t.Errorf("%s: the %s listed the check runs of %s %d times, want once", step, b.name, at.commit(), listed)
					}
				}
				if listed := costPrefixed(proved, "/repos/"+rulesRepo+"/commits/"); listed != len(costProvedHeads) {
					t.Errorf("%s: the %s made %d requests under /commits/, want the %d check-run listings", step, b.name, listed, len(costProvedHeads))
				}
			}
			for _, step := range []string{costStepNone, costStepNoneAt} {
				if none := b.steps.of(step); len(none) != 0 {
					t.Errorf("%s: the %s's loopback GitHub answered %v, want nothing", step, b.name, none)
				}
			}
			want := make([]string, len(costSettingHeads))
			for index, at := range costSettingHeads {
				want[index] = "GET " + costCheckRunsPath(at.commit())
			}
			if calls := costCalls(b.steps.of(costStepSetting)); !slices.Equal(calls, want) {
				t.Errorf("%s: the %s's loopback GitHub answered %q, want the one check-run listing of each setting head, %q", costStepSetting, b.name, calls, want)
			}
		}
	})

	t.Run("no marked read lists the workflow runs of any head", func(t *testing.T) {
		requireRan(t, builds...)
		for _, b := range builds {
			for _, step := range []string{costStepProved, costStepNone, costStepProvedAt, costStepNoneAt, costStepSetting, costStepFallback, costStepUnmarkedOne, costStepUnmarkedMany, costStepFifthFirst, costStepSixthFirst, costStepFifthSecond, costStepSixthSecond} {
				if heads := costWorkflowRunListings(b.steps.of(step)); len(heads) != 0 {
					t.Errorf("%s: the %s listed the workflow runs of %q", step, b.name, heads)
				}
			}
		}
	})

	t.Run("the fifth head reads unread (read_failed) in the results read until the pass lists its workflow runs once, then decides, and its reads ask GitHub for its check runs alone", func(t *testing.T) {
		requireRan(t, head)
		fifth := costFifth
		first := rulesChecks(t, head.reads[costStepFifthFirst].body, "checks", "c-build")
		requireCI(t, first, "unread", "read_failed", fifth.commit(), "")
		if heads := costWorkflowRunListings(head.steps.of(costStepPass)); !slices.Equal(heads, []string{fifth.commit()}) {
			t.Errorf("%s: the head listed the workflow runs of %q, want of %s once", costStepPass, heads, fifth.commit())
		}
		second := rulesChecks(t, head.reads[costStepFifthSecond].body, "checks", "c-build")
		requireCI(t, second, "pass", "success", fifth.commit(), costDerived(fifth.namedBuild()))
		for _, step := range []string{costStepFifthFirst, costStepFifthSecond} {
			if calls := costCalls(head.steps.of(step)); !slices.Equal(calls, []string{"GET " + costCheckRunsPath(fifth.commit())}) {
				t.Errorf("%s: the head's loopback GitHub answered %q, want the one check-run listing of %s", step, calls, fifth.commit())
			}
		}
	})

	t.Run("the sixth head, a merged pull request's final head with no record, reads its check of two suites unread (read_failed) and decides its check of one suite, asking GitHub for its check runs alone", func(t *testing.T) {
		requireRan(t, head)
		sixth := costSixth
		for _, step := range []string{costStepSixthFirst, costStepSixthSecond} {
			body := head.reads[step].body
			requireCI(t, rulesChecks(t, body, "checks", "c-build"), "unread", "read_failed", sixth.commit(), "")
			requireCI(t, rulesChecks(t, body, "checks", "c-lint"), "pass", "success", sixth.commit(), costDerived(sixth.laterLint()))
			if calls := costCalls(head.steps.of(step)); !slices.Equal(calls, []string{"GET " + costCheckRunsPath(sixth.commit())}) {
				t.Errorf("%s: the head's loopback GitHub answered %q, want the one check-run listing of %s", step, calls, sixth.commit())
			}
		}
	})

	t.Run("no settle, of the fifth head before the pass and after it or of any other head, makes a GitHub request", func(t *testing.T) {
		requireRan(t, head)
		for _, step := range []string{costStepSettle, costStepSettleAfterPass} {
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
		for _, step := range []string{costStepProved, costStepNone, costStepProvedAt, costStepNoneAt, costStepSetting, costStepFallback, costStepUnmarkedOne, costStepUnmarkedMany} {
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
