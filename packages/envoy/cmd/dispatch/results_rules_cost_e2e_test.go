//go:build testhooks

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

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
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
	issue, body, logged string
	calls               int
}

type costBuild struct {
	server *rulesServer
	steps  *costSteps

	proved, fifth, sixth, setting, none string
	fallback, fallbackResult            string
	unmarked                            []string
	reads                               map[string]costRead

	settingAsked []string

	ran bool
}

func (b *costBuild) run(t *testing.T) {
	t.Helper()
	b.server = startRulesServer(t)
	b.steps = &costSteps{github: b.server.github}
	b.reads = map[string]costRead{}
	b.steps.during(costStepFixture, func() { b.fixture(t) })
	b.restart(t)
	b.steps.during(costStepImport, func() { b.server.sync(t, costProject, costCommitBefore) })
	b.steps.during(costStepSettle, func() { b.deliver(t) })
	b.loadDocuments(t)
	b.read(t, costStepProved, b.proved, "")
	b.read(t, costStepNone, b.none, "")
	b.read(t, costStepProvedAt, b.proved, costReadAt.commit())
	b.read(t, costStepNoneAt, b.none, costRecordedCommit)
	b.read(t, costStepFallback, b.fallback, "")
	b.read(t, costStepUnmarkedOne, b.unmarked[0], "")
	b.read(t, costStepUnmarkedMany, b.unmarked[1], "")
	if asked := b.wholeRead(t, costFallback); asked != "" {
		t.Errorf("the loaded-marker read requested a whole read of %s, want none", asked)
	}
	b.stampSetting(t)
	b.read(t, costStepSetting, b.setting, "")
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
	b.server.github.setMain(costCommitMoved, costChecksFile)
	b.steps.during(costStepMoved, func() { b.server.sync(t, costProject, costCommitMoved) })
	for _, name := range rulesBackgroundLeases {
		if held, err := duty.LeaseHeld(testwait.Context(t), b.server.database.Pool, name); err != nil || !held {
			t.Errorf("the lease %s reads held %t (%v) at the run's end, want held by the test", name, held, err)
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
	seedHoldCostHistory(t, s.database.Pool, time.Now().UTC().Add(-holdCostHistoryAge).Truncate(time.Second))
}

func (b *costBuild) restart(t *testing.T) {
	t.Helper()
	s := b.server
	testwait.Eventually(t, "the delivery intake to take every envelope of the fixture", func() bool {
		info, err := s.publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return err == nil && info.NumPending == 0 && info.NumAckPending == 0
	})
	s.process.Terminate(t)
	s.process.WaitExit(t, "SIGTERM")

	if _, err := s.database.Pool.Exec(testwait.Context(t), `delete from duty_passes where lease = $1 or lease like $1 || '/%'`, "architecture-import"); err != nil {
		t.Fatalf("clear the import's served periods: %v", err)
	}
	since := len(s.github.served())
	env := maps.Clone(s.env)
	env["DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START"] = "1"
	s.process = startDispatchProcessWith(t, s.database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: s.natsURL, SkipProvision: true, Env: env, SigningKey: rulesSigningKey,
	})
	logOutputOnFailure(t, "the second envoy-dispatch", s.process)
	s.process.waitHealthy(t)
	testwait.Until(t, "the rate reading to ask for "+strings.Join(costRateReading, " and ")+
		" and the architecture import's pass at its start to be skipped", func() (string, bool) {
		var calls []string
		for _, served := range s.github.served()[since:] {
			calls = append(calls, costRequestOf("", served).call())
		}
		read := slices.Contains(calls, costRateReading[0]) && slices.Contains(calls, costRateReading[1])
		imported := slices.ContainsFunc(calls, func(call string) bool { return !slices.Contains(costRateReading, call) })
		skipped := s.process.loggedLine(logLine("dispatch duty: leased pass skipped", "lease", "architecture-import"))
		return strings.Join(calls, ", "), read && (skipped || imported)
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
		key := cirecord.Key(rulesOwner, rulesName, strconv.Itoa(head.number), head.commit())
		testwait.Until(t, "the complete fallback fixture record to carry its verified settlement", func() (string, bool) {
			entry, err := records.Get(key)
			if err != nil {
				t.Fatal(err)
			}
			var state cirecord.State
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
		b.requireStored(t, b.proved, head, "c-build", stored, head.named)
		b.requireStored(t, b.proved, head, "c-lint", "yes", "success")
	}
	for _, at := range costSettingHeads {
		b.requireStored(t, b.setting, at, "c-build", "yes", "success")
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
			t.Fatalf("stamp the setting head %s#%d through the CI reconcile's write: %v", rulesRepo, at.number, err)
		}
		var stamped bool
		if err := pool.QueryRow(testwait.Context(t), `
			select ci_read_sha is not distinct from head_sha and ci_read_version is not distinct from ci_head_version
			  and coalesce(ci_read_version, 0) > 0
			from pull_request_heads where repo = $1 and number = $2 and head_sha = $3`, rulesRepo, at.number, at.commit()).Scan(&stamped); err != nil || !stamped {
			t.Fatalf("the setting head %s#%d reads stamped %t (%v) before its issue's marked read, want stamped at its head", rulesRepo, at.number, stamped, err)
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
	testwait.Until(t, fmt.Sprintf("the stored state of %s of %s at %s to read %s (%s)", check, issue, head.commit(), state, ciCase), func() (string, bool) {
		var stored, storedCase string
		err := b.server.database.Pool.QueryRow(testwait.Context(t), `
			select state, ci_case from check_states
			where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = $4`,
			issue, rulesRepo, head.commit(), check).Scan(&stored, &storedCase)
		return fmt.Sprintf("%s (%s), %v", stored, storedCase, err), err == nil && stored == state && storedCase == ciCase
	})
}

func (b *costBuild) loadDocuments(t *testing.T) {
	t.Helper()
	for _, issue := range append([]string{b.proved, b.none, b.fallback, b.setting}, b.unmarked...) {
		b.server.process.call(t, http.MethodGet, "/api/v1/issues/"+issue+"/artifacts/verification.md/text", "", http.StatusOK)
	}
}

func (b *costBuild) read(t *testing.T, step, issue, at string) {
	t.Helper()
	userAgent := fmt.Sprintf("results-rules-cost/%d", len(b.reads))
	header := asUser(fmt.Sprintf("caller-not-seen-before-%d", len(b.reads)))
	header.Set("User-Agent", userAgent)
	target := "/api/v1/issues/" + issue + "/results"
	if at != "" {
		target += "?at=" + at
	}
	before := len(b.server.process.Output.String())
	var answer httpAnswer
	b.steps.during(step, func() {
		answer = b.server.process.send(t, http.MethodGet, target, "", header)
	})
	if answer.status != http.StatusOK {
		t.Fatalf("%s answered %s", step, answer)
	}
	line := (&e2eServer{process: b.server.process}).requestLineOf(t, userAgent)
	calls, err := strconv.Atoi(line["db_calls"])
	if err != nil {
		t.Fatalf("the request line of %s holds db_calls %q: %v", step, line["db_calls"], err)
	}
	logged := b.server.process.Output.String()[before:]
	b.reads[step] = costRead{issue: issue, body: string(answer.body), logged: logged, calls: calls}
}

func (b *costBuild) requireRan(t *testing.T) {
	t.Helper()
	if !b.ran {
		t.Fatal("the run did not reach its last step, so this step has nothing of it to read")
	}
}

// costStatements is the most database operations each marked read may make: as many for three
// checks as for one.
var costStatements = map[string]int{
	costStepProved:       17,
	costStepProvedAt:     16,
	costStepNone:         11,
	costStepNoneAt:       9,
	costStepSetting:      15,
	costStepFallback:     15,
	costStepUnmarkedOne:  16,
	costStepUnmarkedMany: 16,
}

// costReads is costCalls without the lookup of the App's installation, which a step makes only
// where no earlier one cached it.
func costReads(requests []costRequest) []string {
	return slices.DeleteFunc(costCalls(requests), func(call string) bool {
		return call == "GET /repos/"+rulesRepo+"/installation"
	})
}

// In legacy serving each marked results read stays within its database operations (costStatements)
// and asks the loopback GitHub only for what the subtests below name.
//
// The database carries the CI lane's retained history (seedHoldCostHistory, design 14165 r8, 4.10):
// 2,000 gap rows in four stream epochs and 200 work rows. The limits stay as they are, and every
// read runs under the role's statement_timeout, so a read past it fails the test. Legacy serving
// records no lane activation and its results read does not run the lane hold, so the history is
// inert here and no control of the hold is possible;
// TestResultsRulesCostNoRequestAndOneStatementInEventMode holds that control.
func TestResultsRulesCostNoRequestAndOneStatement(t *testing.T) {
	t.Parallel()
	head := &costBuild{}
	t.Run("the server runs on a database of its own with the fixture, behind the six leases", head.run)

	t.Run("no marked read makes more database operations than its limit", func(t *testing.T) {
		head.requireRan(t)
		for step, most := range costStatements {
			if read := head.reads[step]; read.calls > most {
				t.Errorf("%s: db_calls are %d, want at most %d\nthe server logged during the read:\n%s\nthe loopback GitHub answered: %v",
					step, read.calls, most, read.logged, head.steps.of(step))
			}
		}
	})

	t.Run("the marked writer's read of an issue whose two open pull requests' current heads, each stamped by the CI reconcile, each list a suite their records lack sets ci_read_whole_sha on both heads", func(t *testing.T) {
		head.requireRan(t)
		for index, at := range costSettingHeads {
			if asked := head.settingAsked[index]; asked != at.commit() {
				t.Errorf("%s: the whole-read request of %s#%d reads %q after the read, want %s", costStepSetting, rulesRepo, at.number, asked, at.commit())
			}
		}
	})

	t.Run("each answer carries its checks' verdicts", func(t *testing.T) {
		head.requireRan(t)
		newest := costProvedHeads[len(costProvedHeads)-1]
		proved := head.reads[costStepProved].body
		build := rulesChecks(t, proved, "checks", "c-build")
		requireCI(t, build, "fail", "failure", newest.commit(), costDerived(newest.namedBuild()))
		lint := rulesChecks(t, proved, "checks", "c-lint")
		requireCI(t, lint, "pass", "success", newest.commit(), costDerived(newest.laterLint()))
		for _, at := range costProvedHeads {
			verdict, _ := at.verdict()
			requireDerived(t, build, costDerived(at.namedBuild()), verdict, rulesActionsAppSlug)
			requireDerived(t, lint, costDerived(at.laterLint()), "pass", rulesActionsAppSlug)
		}
		provedAt := head.reads[costStepProvedAt].body
		buildAt := rulesChecks(t, provedAt, "checks", "c-build")
		requireCI(t, buildAt, "pass", "success", costReadAt.commit(), costDerived(costReadAt.namedBuild()))
		requireDerived(t, buildAt, costDerived(costReadAt.namedBuild()), "pass", rulesActionsAppSlug)
		lintAt := rulesChecks(t, provedAt, "checks", "c-lint")
		requireCI(t, lintAt, "pass", "success", costReadAt.commit(), costDerived(costReadAt.laterLint()))
		requireDerived(t, lintAt, costDerived(costReadAt.laterLint()), "pass", rulesActionsAppSlug)
		for _, step := range []string{costStepNone, costStepNoneAt} {
			docs := rulesChecks(t, head.reads[step].body, "checks", "c-docs")
			if docs.CI != nil || len(docs.Results) != 1 || docs.Results[0].Verdict != "pass" || docs.Results[0].NegativeControl != rulesNegativeControl {
				t.Errorf("%s: check c-docs carries ci %+v and results %+v, want no ci and the one pass recorded, naming its negative control", step, docs.CI, docs.Results)
			}
		}
	})

	t.Run("the read loads the matching fixture result and the loaded marker vetoes fallback without a verdict", func(t *testing.T) {
		head.requireRan(t)
		check := rulesChecks(t, head.reads[costStepFallback].body, "checks", "c-build")
		if !slices.ContainsFunc(check.Results, func(result rulesResult) bool {
			return result.ID == head.fallbackResult && result.Verdict == "pass" && result.NegativeControl == rulesNegativeControl
		}) {
			t.Errorf("the read did not load its matching fallback result %s: %+v", head.fallbackResult, check.Results)
		}
		if check.CI == nil || check.CI.State != "unread" || check.CI.Commit != costFallback.commit() || check.CI.Result != "" {
			t.Errorf("the loaded marker created a verdict or failed to veto fallback: %+v", check.CI)
		}
		requireDetail(t, check, "superseded the agent's result")
		if state, found := rulesSubjectState(check, costFallback.commit()); !found || state.Answer != "unknown" {
			t.Errorf("the loaded marker's subject reads %+v (found %t), want unknown", state, found)
		}
	})

	t.Run("canonical configured-App skipped fallbacks count without markers at one and several checks", func(t *testing.T) {
		head.requireRan(t)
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

	t.Run("during each marked read the loopback GitHub records one check-run listing for each head whose suites the read must know, and nothing for any other", func(t *testing.T) {
		head.requireRan(t)
		for step, heads := range map[string][]costHead{
			costStepProved:       costProvedHeads,
			costStepProvedAt:     costProvedHeads,
			costStepNone:         nil,
			costStepNoneAt:       nil,
			costStepSetting:      costSettingHeads,
			costStepFallback:     nil,
			costStepUnmarkedOne:  nil,
			costStepUnmarkedMany: nil,
		} {
			want := make([]string, len(heads))
			for index, at := range heads {
				want[index] = "GET " + costCheckRunsPath(at.commit())
			}
			calls := costCalls(head.steps.of(step))
			if step == costStepProved {
				// The first read to ask GitHub looks up the App's installation, which the later reads reuse.
				calls = costReads(head.steps.of(step))
			}
			if !slices.Equal(calls, want) {
				t.Errorf("%s: the loopback GitHub answered %q, want %q", step, calls, want)
			}
		}
	})

	t.Run("no marked read lists the workflow runs of any head", func(t *testing.T) {
		head.requireRan(t)
		for _, step := range []string{costStepProved, costStepNone, costStepProvedAt, costStepNoneAt, costStepSetting, costStepFallback, costStepUnmarkedOne, costStepUnmarkedMany, costStepFifthFirst, costStepSixthFirst, costStepFifthSecond, costStepSixthSecond} {
			if heads := costWorkflowRunListings(head.steps.of(step)); len(heads) != 0 {
				t.Errorf("%s: the read listed the workflow runs of %q", step, heads)
			}
		}
	})

	t.Run("the fifth head reads unread (read_failed) in the results read until the pass lists its workflow runs once, then decides, and its reads ask GitHub for its check runs alone", func(t *testing.T) {
		head.requireRan(t)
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
		head.requireRan(t)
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
		head.requireRan(t)
		for _, step := range []string{costStepSettle, costStepSettleAfterPass} {
			if requests := head.steps.of(step); len(requests) != 0 {
				t.Errorf("%s: the head's loopback GitHub answered %v, want nothing", step, requests)
			}
		}
	})

	t.Run("outside the test's steps the loopback GitHub answered only the rate reading's GET /app and GET /app/installations", func(t *testing.T) {
		head.requireRan(t)
		for _, request := range head.steps.of("") {
			if !slices.Contains(costRateReading, request.call()) {
				t.Errorf("the loopback GitHub answered %s", request)
			}
		}
	})

	t.Run("the first import reads the repository once for its default branch and the map file's blob once, and the import of the moved head lists .dispatch once, with no read of the repository and no blob read", func(t *testing.T) {
		head.requireRan(t)
		first := head.steps.of(costStepImport)
		if read := costCount(first, "/repos/"+rulesRepo); read != 1 {
			t.Errorf("%s: read the repository %d times, want once for its default branch", costStepImport, read)
		}
		if read := costPrefixed(first, "/repos/"+rulesRepo+"/git/blobs/"); read != 1 {
			t.Errorf("%s: read %d blobs, want the map file's once", costStepImport, read)
		}
		want := []string{"GET /repos/" + rulesRepo + "/commits/main", "GET " + costTreePath(costCommitMoved, ".dispatch")}
		if got := costReads(head.steps.of(costStepMoved)); !slices.Equal(got, want) {
			t.Errorf("%s: the loopback GitHub answered %q, want %q", costStepMoved, got, want)
		}
	})

	t.Run("the test logs the db_calls counts and the loopback GitHub's record", func(t *testing.T) {
		for step, read := range head.reads {
			t.Logf("%s: db_calls %d", step, read.calls)
		}
		if head.steps != nil {
			t.Logf("every request the loopback GitHub answered, in order:\n%s", head.steps)
		}
	})
}
