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
	costProjectEvent       = "RCA"
	costBuildJobEvent      = "build / test"
	costLintJobEvent       = "lint / lint"
	costNamedWorkflowEvent = ".github/workflows/ci.yaml"
	costOtherWorkflowEvent = ".github/workflows/by-hand.yaml"
	costStartedEvent       = "2026-12-03T09:00:00Z"
	costJobStartedEvent    = "2026-12-03T09:01:00Z"
	costLaterStartedEvent  = "2026-12-03T09:02:00Z"
)

var costChecksFileEvent = fmt.Sprintf("app_id: 15368\napps:\n  CodeQL: 57789\nworkflows:\n  %s: %s\n", costBuildJobEvent, costNamedWorkflowEvent)

var (
	costCommitBeforeEvent   = costCommitEvent(9001)
	costCommitMovedEvent    = costCommitEvent(9002)
	costRecordedCommitEvent = costCommitEvent(9003)
)

func costCommitEvent(n int) string { return fmt.Sprintf("7388%036d", n) }

type costHeadEvent struct {
	number int
	named  string
}

var (
	costProvedHeadsEvent  = []costHeadEvent{{701, "success"}, {702, "success"}, {703, "success"}, {704, "failure"}}
	costFifthEvent        = costHeadEvent{705, "success"}
	costSixthEvent        = costHeadEvent{706, "success"}
	costFallbackEvent     = costHeadEvent{709, "skipped"}
	costUnmarkedEvent     = []costHeadEvent{{710, "skipped"}, {711, "skipped"}}
	costSettingHeadsEvent = []costHeadEvent{{707, "success"}, {708, "success"}}
	costReadAtEvent       = costProvedHeadsEvent[0]
)

func (h costHeadEvent) commit() string { return costCommitEvent(h.number) }

func (h costHeadEvent) namedSuite() int64 { return int64(73880000 + 10*h.number + 1) }
func (h costHeadEvent) otherSuite() int64 { return int64(73880000 + 10*h.number + 2) }
func (h costHeadEvent) namedRunID() int64 { return int64(48800000 + 10*h.number + 1) }
func (h costHeadEvent) otherRunID() int64 { return int64(48800000 + 10*h.number + 2) }
func (h costHeadEvent) otherBuild() int64 { return int64(100*h.number + 1) }
func (h costHeadEvent) namedBuild() int64 { return int64(100*h.number + 2) }
func (h costHeadEvent) lint() int64       { return int64(100*h.number + 3) }
func (h costHeadEvent) laterLint() int64  { return int64(100*h.number + 4) }

func (h costHeadEvent) verdict() (answered, stored string) {
	if h.named == "failure" {
		return "fail", "no"
	}
	return "pass", "yes"
}

func (h costHeadEvent) workflowRuns() []rulesWorkflowRunEvent {
	if h == costFallbackEvent || slices.Contains(costUnmarkedEvent, h) {
		return []rulesWorkflowRunEvent{{ID: h.namedRunID(), CheckSuiteID: h.namedSuite(), Path: costNamedWorkflowEvent,
			Event: "pull_request", RunAttempt: 1, RunStartedAt: costStartedEvent, Conclusion: "success"}}
	}
	return []rulesWorkflowRunEvent{
		{ID: h.namedRunID(), CheckSuiteID: h.namedSuite(), Path: costNamedWorkflowEvent, Event: "pull_request", RunAttempt: 1,
			RunStartedAt: costStartedEvent, Conclusion: h.named},
		{ID: h.otherRunID(), CheckSuiteID: h.otherSuite(), Path: costOtherWorkflowEvent, Event: "workflow_dispatch", RunAttempt: 1,
			RunStartedAt: costStartedEvent, Conclusion: "success"},
	}
}

func (h costHeadEvent) namedWorkflowRun() rulesWorkflowRunEvent { return h.workflowRuns()[0] }
func (h costHeadEvent) otherWorkflowRun() rulesWorkflowRunEvent { return h.workflowRuns()[1] }

func (h costHeadEvent) checkRuns() []map[string]any {
	if slices.Contains(costUnmarkedEvent, h) {
		codeql := rulesSuiteRunEvent(h.namedBuild(), "CodeQL", "skipped", h.otherSuite(), costJobStartedEvent)
		codeql["app"] = map[string]any{"id": 57789, "slug": "github-advanced-security"}
		return []map[string]any{codeql, rulesSuiteRunEvent(h.lint(), costLintJobEvent, "success", h.namedSuite(), costJobStartedEvent)}
	}
	if h == costFallbackEvent {
		return []map[string]any{
			rulesSuiteRunEvent(h.namedBuild(), costBuildJobEvent, "skipped", h.namedSuite(), costJobStartedEvent),
			rulesSuiteRunEvent(h.lint(), costLintJobEvent, "success", h.namedSuite(), costJobStartedEvent),
		}
	}
	return []map[string]any{
		rulesSuiteRunEvent(h.otherBuild(), costBuildJobEvent, "success", h.otherSuite(), costJobStartedEvent),
		rulesSuiteRunEvent(h.namedBuild(), costBuildJobEvent, h.named, h.namedSuite(), costJobStartedEvent),
		rulesSuiteRunEvent(h.lint(), costLintJobEvent, "success", h.namedSuite(), costJobStartedEvent),
		rulesSuiteRunEvent(h.laterLint(), costLintJobEvent, "success", h.namedSuite(), costLaterStartedEvent),
	}
}

func (h costHeadEvent) runsOf(suite int64) []map[string]any {
	return slices.DeleteFunc(h.checkRuns(), func(run map[string]any) bool {
		return run["check_suite"].(map[string]any)["id"] != suite
	})
}

func costDerivedEvent(id int64) string { return "ci-run:" + strconv.FormatInt(id, 10) }

func costCheckBlockEvent(id, name string) string {
	return rulesCheckBlockEvent(id, fmt.Sprintf("ci_check=%q when=\"before_merge\" ", name), "The job passes at the head.")
}

const (
	costStepFixtureEvent      = "the fixture"
	costStepImportEvent       = "the first dispatch architecture-sync"
	costStepSettleEvent       = "the listener's webhooks and the settles they cause"
	costStepProvedEvent       = "the marked read of the issue whose checks CI proves at four heads"
	costStepNoneEvent         = "the marked read of the issue whose check CI proves nothing"
	costStepFallbackEvent     = "the marked read with a loaded matching fallback supersession marker"
	costStepUnmarkedOneEvent  = "the marked read with one unmarked canonical-CodeQL skipped fallback"
	costStepUnmarkedManyEvent = "the marked read with three unmarked canonical-CodeQL skipped fallbacks"
	costStepProvedAtEvent     = "the marked read at one of its heads of the issue whose checks CI proves"
	costStepNoneAtEvent       = "the marked read at the commit of its recorded pass of the issue whose check CI proves nothing"
	costStepSettingEvent      = "the marked read of the issue of the two setting heads"
	costStepFifthFirstEvent   = "the first marked read of the fifth head's issue"
	costStepSixthFirstEvent   = "the first marked read of the sixth head's issue"
	costStepFifthDelivered    = "the fifth head's withheld workflow_run and the settle it causes"
	costStepSixthDelivered    = "the sixth head's webhooks, after its pull request merged"
	costStepFifthSecondEvent  = "the second marked read of the fifth head's issue"
	costStepSixthSecondEvent  = "the second marked read of the sixth head's issue"
	costStepMovedEvent        = "the dispatch architecture-sync of the moved head"
)

var costHeadReads = []string{
	costStepProvedEvent, costStepNoneEvent, costStepProvedAtEvent, costStepNoneAtEvent, costStepSettingEvent,
	costStepFallbackEvent, costStepUnmarkedOneEvent, costStepUnmarkedManyEvent,
	costStepFifthFirstEvent, costStepSixthFirstEvent, costStepFifthSecondEvent, costStepSixthSecondEvent,
}

type costRequestEvent struct {
	step, method, path string
	query              url.Values
}

func costRequestOfEvent(step, served string) costRequestEvent {
	method, target, _ := strings.Cut(served, " ")
	path, rawQuery, _ := strings.Cut(target, "?")
	query, _ := url.ParseQuery(rawQuery)
	return costRequestEvent{step: step, method: method, path: path, query: query}
}

func (r costRequestEvent) call() string { return r.method + " " + r.path }

func (r costRequestEvent) String() string {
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

type costWindowEvent struct {
	step     string
	from, to int
}

type costStepsEvent struct {
	github  *rulesGitHubEvent
	windows []costWindowEvent
}

func (s *costStepsEvent) during(step string, do func()) {
	from := len(s.github.served())
	do()
	s.windows = append(s.windows, costWindowEvent{step: step, from: from, to: len(s.github.served())})
}

func (s *costStepsEvent) all() []costRequestEvent {
	served := s.github.served()
	requests := make([]costRequestEvent, len(served))
	for i, request := range served {
		requests[i] = costRequestOfEvent("", request)
	}
	for _, window := range s.windows {
		for i := window.from; i < window.to; i++ {
			requests[i].step = window.step
		}
	}
	return requests
}

func (s *costStepsEvent) of(step string) []costRequestEvent {
	var requests []costRequestEvent
	for _, request := range s.all() {
		if request.step == step {
			requests = append(requests, request)
		}
	}
	return requests
}

func (s *costStepsEvent) String() string {
	var text strings.Builder
	for _, request := range s.all() {
		text.WriteString(request.String() + "\n")
	}
	return text.String()
}

func costCallsEvent(requests []costRequestEvent) []string {
	calls := make([]string, len(requests))
	for i, request := range requests {
		calls[i] = request.call()
	}
	slices.Sort(calls)
	return calls
}

func costCountEvent(requests []costRequestEvent, path string) int {
	count := 0
	for _, request := range requests {
		if request.method == http.MethodGet && request.path == path {
			count++
		}
	}
	return count
}

func costPrefixedEvent(requests []costRequestEvent, prefix string) int {
	count := 0
	for _, request := range requests {
		if request.method == http.MethodGet && strings.HasPrefix(request.path, prefix) {
			count++
		}
	}
	return count
}

func costWorkflowRunListingsEvent(requests []costRequestEvent) []string {
	var heads []string
	for _, request := range requests {
		if strings.HasSuffix(request.path, "/actions/runs") {
			heads = append(heads, request.query.Get("head_sha"))
		}
	}
	return heads
}

func costTreePathEvent(commit, directory string) string {
	return "/repos/" + rulesRepoEvent + "/git/trees/" + commit + ":" + directory
}

var costRateReadingEvent = []string{"GET /app", "GET /app/installations"}

type costReadEvent struct {
	issue, body string
	calls       int
}

type costBuildEvent struct {
	name                                string
	base                                bool
	dispatch, listener                  string
	server                              *rulesServerEvent
	steps                               *costStepsEvent
	proved, fifth, sixth, setting, none string
	fallback, fallbackResult            string
	unmarked                            []string
	reads                               map[string]costReadEvent
	ran                                 bool
}

func (b *costBuildEvent) run(t *testing.T) {
	t.Helper()
	b.server = startRulesServerOnEvent(t, b.dispatch, b.listener)
	b.steps = &costStepsEvent{github: b.server.github}
	b.reads = map[string]costReadEvent{}
	b.steps.during(costStepFixtureEvent, func() { b.fixture(t) })
	b.restart(t)
	b.steps.during(costStepImportEvent, func() { b.server.sync(t, costProjectEvent, costCommitBeforeEvent) })
	b.steps.during(costStepSettleEvent, func() { b.deliver(t) })
	b.read(t, costStepProvedEvent, b.proved, "")
	b.read(t, costStepNoneEvent, b.none, "")
	b.read(t, costStepProvedAtEvent, b.proved, costReadAtEvent.commit())
	b.read(t, costStepNoneAtEvent, b.none, costRecordedCommitEvent)
	b.read(t, costStepFallbackEvent, b.fallback, "")
	b.read(t, costStepUnmarkedOneEvent, b.unmarked[0], "")
	b.read(t, costStepUnmarkedManyEvent, b.unmarked[1], "")
	b.read(t, costStepSettingEvent, b.setting, "")
	if !b.base {
		b.read(t, costStepFifthFirstEvent, b.fifth, "")
		b.read(t, costStepSixthFirstEvent, b.sixth, "")
		b.steps.during(costStepFifthDelivered, func() { b.deliverFifth(t) })
		b.steps.during(costStepSixthDelivered, func() { b.deliverSixth(t) })
		b.read(t, costStepFifthSecondEvent, b.fifth, "")
		b.read(t, costStepSixthSecondEvent, b.sixth, "")
	}
	b.server.github.setMain(costCommitMovedEvent, costChecksFileEvent)
	b.steps.during(costStepMovedEvent, func() { b.server.sync(t, costProjectEvent, costCommitMovedEvent) })
	for _, name := range rulesBackgroundLeasesEvent {
		if held, err := duty.LeaseHeld(testwait.Context(t), b.server.database.Pool, name); err != nil || !held {
			t.Errorf("the %s's lease %s reads held %t (%v) at the run's end, want held by the test", b.name, name, held, err)
		}
	}
	b.ran = true
}

func (b *costBuildEvent) fixture(t *testing.T) {
	t.Helper()
	s := b.server
	s.github.setMain(costCommitBeforeEvent, costChecksFileEvent)
	for _, head := range slices.Concat(costProvedHeadsEvent, []costHeadEvent{costFifthEvent, costSixthEvent, costFallbackEvent}, costUnmarkedEvent, costSettingHeadsEvent) {
		s.github.setRuns(rulesRepoEvent, head.commit(), head.checkRuns()...)
		s.github.setWorkflowRuns(rulesRepoEvent, head.commit(), head.workflowRuns()...)
	}
	s.project(t, costProjectEvent, "")
	s.importFrom(t, costProjectEvent)
	b.proved = s.issue(t, costProjectEvent, "Checks CI proves at four heads", rulesRepoEvent,
		costCheckBlockEvent("c-build", costBuildJobEvent)+costCheckBlockEvent("c-lint", costLintJobEvent))
	b.fifth = s.issue(t, costProjectEvent, "A check whose record lacks a workflow run", rulesRepoEvent, costCheckBlockEvent("c-build", costBuildJobEvent))
	b.sixth = s.issue(t, costProjectEvent, "Checks at a merged head delivered after the merge", rulesRepoEvent,
		costCheckBlockEvent("c-build", costBuildJobEvent)+costCheckBlockEvent("c-lint", costLintJobEvent))
	b.none = s.issue(t, costProjectEvent, "A check CI proves nothing of", "", rulesCheckBlockEvent("c-docs", "", "The guide states the rule."))
	b.setting = s.issue(t, costProjectEvent, "A check at two heads whose records hold one of the suites GitHub lists", rulesRepoEvent,
		costCheckBlockEvent("c-build", costBuildJobEvent))
	b.fallback = s.issue(t, costProjectEvent, "A skipped job whose fallback has a loaded supersession marker", rulesRepoEvent,
		costCheckBlockEvent("c-build", costBuildJobEvent))
	s.openPullRequest(t, b.fallback, rulesRepoEvent, costFallbackEvent.number, costFallbackEvent.commit())
	if err := s.database.Pool.QueryRow(testwait.Context(t), `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
			check_sha256, role, commit_sha, commit_repo, verdict, negative_control, actor,
			ci_absent, ci_superseded, ci_superseding_run_id)
		select $1, $1, d.artifact_id, d.block_id, d.changed_version, d.text_sha256, 'tester', $2, $3,
			'pass', $4, '{"kind":"user","id":"alice"}'::jsonb, true, 2, $5
		from document_blocks d join artifacts a on a.id = d.artifact_id
		where a.issue_key = $1 and a.name = 'verification.md' and d.block_id = 'c-build'
		returning id::text`, b.fallback, costFallbackEvent.commit(), rulesRepoEvent, rulesNegativeControlEvent,
		costFallbackEvent.namedBuild()+1000000).Scan(&b.fallbackResult); err != nil {
		t.Fatalf("seed the matching fallback and loaded failure marker: %v", err)
	}
	for index, head := range costUnmarkedEvent {
		var checks strings.Builder
		for block := 1; block <= 1+2*index; block++ {
			checks.WriteString(costCheckBlockEvent(fmt.Sprintf("c-codeql-%d", block), "CodeQL"))
		}
		issue := s.issue(t, costProjectEvent, "Unmarked canonical-CodeQL skipped fallbacks", rulesRepoEvent, checks.String())
		b.unmarked = append(b.unmarked, issue)
		s.openPullRequest(t, issue, rulesRepoEvent, head.number, head.commit())
		if _, err := s.database.Pool.Exec(testwait.Context(t), `
			insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
				check_sha256, role, commit_sha, commit_repo, verdict, negative_control, actor, ci_absent)
			select $1, $1, d.artifact_id, d.block_id, d.changed_version, d.text_sha256, 'tester', $2, $3,
				'pass', $4, '{"kind":"user","id":"alice"}'::jsonb, true
			from document_blocks d join artifacts a on a.id = d.artifact_id
			where a.issue_key = $1 and a.name = 'verification.md' and d.block_id like 'c-codeql-%'`,
			issue, head.commit(), rulesRepoEvent, rulesNegativeControlEvent); err != nil {
			t.Fatalf("seed unmarked configured-App fallback rows: %v", err)
		}
	}
	for _, head := range costProvedHeadsEvent {
		s.openPullRequest(t, b.proved, rulesRepoEvent, head.number, head.commit())
	}
	s.openPullRequest(t, b.fifth, rulesRepoEvent, costFifthEvent.number, costFifthEvent.commit())
	s.mergedPullRequest(t, b.sixth, rulesRepoEvent, costSixthEvent.number, costSixthEvent.commit())
	for _, head := range costSettingHeadsEvent {
		s.openPullRequest(t, b.setting, rulesRepoEvent, head.number, head.commit())
	}
	control := rulesNegativeControlEvent
	if answer := s.postResult(t, rulesResultRoutesEvent[0], b.none, "c-docs", "pass", costRecordedCommitEvent, &control); answer.status != http.StatusCreated {
		t.Fatalf("record the pass of c-docs: %s", answer)
	}
}

func (b *costBuildEvent) restart(t *testing.T) {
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
	if b.base {
		// The base build's import passes on a timer and makes its first pass at start only on this hook.
		env["DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START"] = "1"
	}
	s.process = startDispatchProcessWith(t, s.database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: s.natsURL, SkipProvision: true, Env: env, Binary: b.dispatch, SigningKey: rulesSigningKeyEvent,
	})
	logOutputOnFailureEvent(t, "the "+b.name+"'s second envoy-dispatch", s.process)
	s.process.waitHealthy(t)
	testwait.Until(t, "the "+b.name+"'s rate reading to ask for "+strings.Join(costRateReadingEvent, " and ")+
		" and the architecture import's pass at its start to be skipped", func() (string, bool) {
		var calls []string
		for _, served := range s.github.served()[since:] {
			calls = append(calls, costRequestOfEvent("", served).call())
		}
		read := slices.Contains(calls, costRateReadingEvent[0]) && slices.Contains(calls, costRateReadingEvent[1])
		imported := slices.ContainsFunc(calls, func(call string) bool { return !slices.Contains(costRateReadingEvent, call) })
		skipped := s.process.logged(`msg="dispatch duty: leased pass skipped"`, "lease=architecture-import")
		return strings.Join(calls, ", "), read && (skipped || imported)
	})
}

func (b *costBuildEvent) deliver(t *testing.T) {
	t.Helper()
	listener := b.server.listener
	for _, head := range costProvedHeadsEvent {
		listener.postWholeHead(t, rulesRepoEvent, head.commit(), head.number, head.checkRuns(), head.workflowRuns()...)
	}
	fifth := costFifthEvent
	listener.postCheckRuns(t, rulesRepoEvent, fifth.commit(), fifth.number, fifth.checkRuns()...)
	listener.postWorkflowRuns(t, rulesRepoEvent, fifth.commit(), fifth.number, fifth.otherWorkflowRun())
	for _, suite := range rulesSuitesOf(fifth.checkRuns()) {
		listener.postCheckSuite(t, rulesRepoEvent, fifth.commit(), fifth.number, suite)
	}
	for _, at := range costSettingHeadsEvent {
		listener.postWholeHead(t, rulesRepoEvent, at.commit(), at.number, at.runsOf(at.namedSuite()), at.namedWorkflowRun())
	}
	listener.postWholeHead(t, rulesRepoEvent, costFallbackEvent.commit(), costFallbackEvent.number,
		costFallbackEvent.checkRuns(), costFallbackEvent.workflowRuns()...)
	for _, head := range costUnmarkedEvent {
		listener.postWholeHead(t, rulesRepoEvent, head.commit(), head.number, head.checkRuns(), head.workflowRuns()...)
	}
	for _, head := range costProvedHeadsEvent {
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
	for _, at := range costSettingHeadsEvent {
		b.requireStored(t, b.setting, at, "c-build", "yes", settingCase)
	}
	if b.base {
		return
	}
	b.requireStored(t, b.fifth, costFifthEvent, "c-build", "unknown", "read_failed")
}

func (b *costBuildEvent) deliverFifth(t *testing.T) {
	t.Helper()
	b.server.listener.postWorkflowRuns(t, rulesRepoEvent, costFifthEvent.commit(), costFifthEvent.number, costFifthEvent.namedWorkflowRun())
	b.requireStored(t, b.fifth, costFifthEvent, "c-build", "yes", "success")
}

func (b *costBuildEvent) deliverSixth(t *testing.T) {
	t.Helper()
	b.server.listener.postWholeHead(t, rulesRepoEvent, costSixthEvent.commit(), costSixthEvent.number, costSixthEvent.checkRuns(), costSixthEvent.workflowRuns()...)
}

func (b *costBuildEvent) requireStored(t *testing.T, issue string, head costHeadEvent, check, state, ciCase string) {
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
			issue, rulesRepoEvent, head.commit(), check).Scan(&stored, &storedCase)
		return fmt.Sprintf("%s (%s), %v", stored, storedCase, err), err == nil && stored == state && (ciCase == "" || storedCase == ciCase)
	})
}

func (b *costBuildEvent) read(t *testing.T, step, issue, at string) {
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
	b.reads[step] = costReadEvent{issue: issue, body: string(answer.body), calls: calls}
}

func requireRanEvent(t *testing.T, builds ...*costBuildEvent) {
	t.Helper()
	for _, b := range builds {
		if !b.ran {
			t.Fatalf("the %s's run did not reach its last step, so this step has nothing of it to read", b.name)
		}
	}
}

// The check c-read-cost-surface in event serving, where the results read and the check states
// settler read CI evidence from Dispatch's CI record alone: with the base's build and the head's
// each serving the event mode, each marked read of the head's build sends GitHub no request, for CI
// or anything else, and makes at most the base's statements plus one for an issue whose checks CI
// proves, and at most the base's for one with none; no settle and no CI delivery's intake
// asks GitHub anything; each answer carries its checks' verdicts at both builds; a head whose
// record lacks a workflow run reads unread (read_failed), naming it, until its webhook arrives,
// and a merged pull request's final head reads unread while its record holds no row and decides
// once its webhooks are stored; and the architecture import makes the base's requests.
func TestResultsRulesCostNoRequestAndOneStatementInEventMode(t *testing.T) {
	t.Parallel()
	baseDispatch, baseListener := rulesBaseBinariesEvent(t)
	base := &costBuildEvent{name: "base's build", base: true, dispatch: baseDispatch, listener: baseListener}
	head := &costBuildEvent{name: "head's build"}
	builds := []*costBuildEvent{base, head}

	for _, b := range builds {
		t.Run("the "+b.name+" runs on a database of its own with the fixture, behind the leases "+strings.Join(rulesBackgroundLeasesEvent, ", "), b.run)
	}

	t.Run("the head's db_calls are at most the base's for the issue with no CI check, and at most the base's plus one for the issues whose checks CI proves, also at a commit, each build serving the event mode", func(t *testing.T) {
		requireRanEvent(t, builds...)
		for _, row := range []struct {
			step  string
			extra int
		}{
			{costStepNoneEvent, 0},
			{costStepNoneAtEvent, 0},
			{costStepProvedEvent, 1},
			{costStepProvedAtEvent, 1},
			{costStepSettingEvent, 1},
			{costStepFallbackEvent, 1},
			{costStepUnmarkedOneEvent, 1},
			{costStepUnmarkedManyEvent, 1},
		} {
			if baseCalls, headCalls := base.reads[row.step].calls, head.reads[row.step].calls; headCalls > baseCalls+row.extra {
				t.Errorf("%s: the head's db_calls are %d, want at most the base's %d plus %d", row.step, headCalls, baseCalls, row.extra)
			}
		}
	})

	t.Run("each answer carries its checks' verdicts", func(t *testing.T) {
		requireRanEvent(t, builds...)
		newest := costProvedHeadsEvent[len(costProvedHeadsEvent)-1]
		for _, b := range builds {
			t.Run(b.name, func(t *testing.T) {
				proved := b.reads[costStepProvedEvent].body
				build := rulesChecksEvent(t, proved, "checks", "c-build")
				requireCIEvent(t, build, "fail", "failure", newest.commit(), costDerivedEvent(newest.namedBuild()))
				lint := rulesChecksEvent(t, proved, "checks", "c-lint")
				requireCIEvent(t, lint, "pass", "success", newest.commit(), costDerivedEvent(newest.laterLint()))
				for _, at := range costProvedHeadsEvent {
					verdict, _ := at.verdict()
					requireDerivedEvent(t, build, costDerivedEvent(at.namedBuild()), verdict, rulesActionsAppSlugEvent)
					requireDerivedEvent(t, lint, costDerivedEvent(at.laterLint()), "pass", rulesActionsAppSlugEvent)
				}
				provedAt := b.reads[costStepProvedAtEvent].body
				buildAt := rulesChecksEvent(t, provedAt, "checks", "c-build")
				requireCIEvent(t, buildAt, "pass", "success", costReadAtEvent.commit(), costDerivedEvent(costReadAtEvent.namedBuild()))
				requireDerivedEvent(t, buildAt, costDerivedEvent(costReadAtEvent.namedBuild()), "pass", rulesActionsAppSlugEvent)
				lintAt := rulesChecksEvent(t, provedAt, "checks", "c-lint")
				requireCIEvent(t, lintAt, "pass", "success", costReadAtEvent.commit(), costDerivedEvent(costReadAtEvent.laterLint()))
				requireDerivedEvent(t, lintAt, costDerivedEvent(costReadAtEvent.laterLint()), "pass", rulesActionsAppSlugEvent)
				for _, step := range []string{costStepNoneEvent, costStepNoneAtEvent} {
					docs := rulesChecksEvent(t, b.reads[step].body, "checks", "c-docs")
					if docs.CI != nil || len(docs.Results) != 1 || docs.Results[0].Verdict != "pass" || docs.Results[0].NegativeControl != rulesNegativeControlEvent {
						t.Errorf("%s: check c-docs carries ci %+v and results %+v, want no ci and the one pass recorded, naming its negative control", step, docs.CI, docs.Results)
					}
				}
			})
		}
	})

	t.Run("both builds load the matching fixture result and the head's loaded marker vetoes fallback without a verdict", func(t *testing.T) {
		requireRanEvent(t, builds...)
		for _, b := range builds {
			check := rulesChecksEvent(t, b.reads[costStepFallbackEvent].body, "checks", "c-build")
			if !slices.ContainsFunc(check.Results, func(result rulesResultEvent) bool {
				return result.ID == b.fallbackResult && result.Verdict == "pass" && result.NegativeControl == rulesNegativeControlEvent
			}) {
				t.Errorf("the %s did not load its matching fallback result %s: %+v", b.name, b.fallbackResult, check.Results)
			}
			if !b.base {
				if check.CI == nil || check.CI.State != "unread" || check.CI.Commit != costFallbackEvent.commit() || check.CI.Result != "" {
					t.Errorf("the loaded marker created a verdict or failed to veto fallback: %+v", check.CI)
				}
				requireDetailEvent(t, check, "superseded the agent's result")
				if state, found := rulesSubjectStateEvent(check, costFallbackEvent.commit()); !found || state.Answer != "unknown" {
					t.Errorf("the loaded marker's subject reads %+v (found %t), want unknown", state, found)
				}
			}
		}
		if baseCalls, headCalls := costCallsEvent(base.steps.of(costStepFallbackEvent)), costCallsEvent(head.steps.of(costStepFallbackEvent)); !slices.Equal(baseCalls, headCalls) {
			t.Errorf("%s: the head's loopback GitHub answered %q, the base's %q", costStepFallbackEvent, headCalls, baseCalls)
		}
	})

	t.Run("canonical configured-App skipped fallbacks count without markers at one and several checks", func(t *testing.T) {
		requireRanEvent(t, builds...)
		for index, step := range []string{costStepUnmarkedOneEvent, costStepUnmarkedManyEvent} {
			for block := 1; block <= 1+2*index; block++ {
				check := rulesChecksEvent(t, head.reads[step].body, "checks", fmt.Sprintf("c-codeql-%d", block))
				if check.CI != nil {
					t.Errorf("%s: skipped job created CI verdict %+v", step, check.CI)
				}
				if state, found := rulesSubjectStateEvent(check, costUnmarkedEvent[index].commit()); !found || state.Answer != "yes" {
					t.Errorf("%s: fallback standing %+v (found %t), want yes", step, state, found)
				}
			}
			if baseCalls, headCalls := costCallsEvent(base.steps.of(step)), costCallsEvent(head.steps.of(step)); !slices.Equal(baseCalls, headCalls) {
				t.Errorf("%s: the head's loopback GitHub answered %q, the base's %q", step, headCalls, baseCalls)
			}
		}
	})

	t.Run("during each marked read the head's loopback GitHub answers nothing, for CI or anything else, and the base's answers nothing for the issue with no CI check", func(t *testing.T) {
		requireRanEvent(t, builds...)
		for _, step := range costHeadReads {
			if requests := head.steps.of(step); len(requests) != 0 {
				t.Errorf("%s: the head's loopback GitHub answered %v, want nothing", step, requests)
			}
		}
		for _, step := range []string{costStepNoneEvent, costStepNoneAtEvent} {
			if requests := base.steps.of(step); len(requests) != 0 {
				t.Errorf("%s: the base's loopback GitHub answered %v, want nothing", step, requests)
			}
		}
	})

	t.Run("no marked read lists the workflow runs of any head", func(t *testing.T) {
		requireRanEvent(t, builds...)
		for _, b := range builds {
			for _, step := range costHeadReads {
				if heads := costWorkflowRunListingsEvent(b.steps.of(step)); len(heads) != 0 {
					t.Errorf("%s: the %s listed the workflow runs of %q", step, b.name, heads)
				}
			}
		}
	})

	t.Run("the fifth head reads unread (read_failed) in the results read, naming the workflow run its record lacks, until that workflow_run is delivered, then decides", func(t *testing.T) {
		requireRanEvent(t, head)
		fifth := costFifthEvent
		first := rulesChecksEvent(t, head.reads[costStepFifthFirstEvent].body, "checks", "c-build")
		requireCIEvent(t, first, "unread", "read_failed", fifth.commit(), "")
		requireDetailEvent(t, first, fmt.Sprintf("the record holds no workflow run of check suite %d, a GitHub Actions suite", fifth.namedSuite()))
		second := rulesChecksEvent(t, head.reads[costStepFifthSecondEvent].body, "checks", "c-build")
		requireCIEvent(t, second, "pass", "success", fifth.commit(), costDerivedEvent(fifth.namedBuild()))
	})

	t.Run("the sixth head, a merged pull request's final head, reads both its checks unread (read_failed) while its record holds no row, and decides both once its webhooks are stored", func(t *testing.T) {
		requireRanEvent(t, head)
		sixth := costSixthEvent
		first := head.reads[costStepSixthFirstEvent].body
		for _, id := range []string{"c-build", "c-lint"} {
			check := rulesChecksEvent(t, first, "checks", id)
			requireCIEvent(t, check, "unread", "read_failed", sixth.commit(), "")
			requireDetailEvent(t, check, "the record holds no row of the head")
		}
		second := head.reads[costStepSixthSecondEvent].body
		requireCIEvent(t, rulesChecksEvent(t, second, "checks", "c-build"), "pass", "success", sixth.commit(), costDerivedEvent(sixth.namedBuild()))
		requireCIEvent(t, rulesChecksEvent(t, second, "checks", "c-lint"), "pass", "success", sixth.commit(), costDerivedEvent(sixth.laterLint()))
	})

	t.Run("no settle, of any head before a late webhook or after it, and no CI intake of a webhook makes a GitHub request", func(t *testing.T) {
		requireRanEvent(t, head)
		for _, step := range []string{costStepSettleEvent, costStepFifthDelivered, costStepSixthDelivered} {
			if requests := head.steps.of(step); len(requests) != 0 {
				t.Errorf("%s: the head's loopback GitHub answered %v, want nothing", step, requests)
			}
		}
	})

	t.Run("outside the test's steps each loopback GitHub answered only the rate reading's GET /app and GET /app/installations", func(t *testing.T) {
		requireRanEvent(t, builds...)
		for _, b := range builds {
			for _, request := range b.steps.of("") {
				if !slices.Contains(costRateReadingEvent, request.call()) {
					t.Errorf("the %s's loopback GitHub answered %s", b.name, request)
				}
			}
		}
	})

	t.Run("the head's first import reads the repository once for its default branch and the map file's blob once; its import of the moved head makes the base's requests there, with one listing of .dispatch in place of the listing of .dispatch/architecture, and no read of the repository and no blob read", func(t *testing.T) {
		requireRanEvent(t, builds...)
		first := head.steps.of(costStepImportEvent)
		if read := costCountEvent(first, "/repos/"+rulesRepoEvent); read != 1 {
			t.Errorf("%s: the head read the repository %d times, want once for its default branch", costStepImportEvent, read)
		}
		if read := costPrefixedEvent(first, "/repos/"+rulesRepoEvent+"/git/blobs/"); read != 1 {
			t.Errorf("%s: the head read %d blobs, want the map file's once", costStepImportEvent, read)
		}
		baseListing, headListing := "GET "+costTreePathEvent(costCommitMovedEvent, ".dispatch/architecture"), "GET "+costTreePathEvent(costCommitMovedEvent, ".dispatch")
		var want []string
		for _, call := range costCallsEvent(base.steps.of(costStepMovedEvent)) {
			if call == baseListing {
				call = headListing
			}
			want = append(want, call)
		}
		slices.Sort(want)
		if !slices.Contains(want, headListing) {
			t.Errorf("%s: the base's loopback GitHub answered %q, which holds no %s", costStepMovedEvent, want, baseListing)
		}
		if got := costCallsEvent(head.steps.of(costStepMovedEvent)); !slices.Equal(got, want) {
			t.Errorf("%s: the head's loopback GitHub answered %q, want %q", costStepMovedEvent, got, want)
		}
	})

	t.Run("the test logs the db_calls counts and each loopback GitHub's record", func(t *testing.T) {
		for _, step := range []string{costStepProvedEvent, costStepNoneEvent, costStepProvedAtEvent, costStepNoneAtEvent, costStepSettingEvent, costStepFallbackEvent, costStepUnmarkedOneEvent, costStepUnmarkedManyEvent} {
			t.Logf("%s: db_calls %d at the base, %d at the head", step, base.reads[step].calls, head.reads[step].calls)
		}
		for _, step := range []string{costStepFifthFirstEvent, costStepSixthFirstEvent, costStepFifthSecondEvent, costStepSixthSecondEvent} {
			t.Logf("%s: db_calls %d at the head", step, head.reads[step].calls)
		}
		for _, b := range builds {
			if b.steps != nil {
				t.Logf("every request the %s's loopback GitHub answered, in order:\n%s", b.name, b.steps)
			}
		}
	})
}
