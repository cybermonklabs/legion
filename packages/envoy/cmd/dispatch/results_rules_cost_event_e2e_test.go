package main

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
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
	costStepFirstReadsEvent   = "the first batch of marked results reads"
	costStepLaterReadsEvent   = "the batch of marked results reads after the late deliveries"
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

// costReadsEvent leaves out the lookup of the App's installation, which a step makes only where no
// earlier one cached it.
func costReadsEvent(requests []costRequestEvent) []string {
	var calls []string
	for _, request := range requests {
		if call := request.call(); call != "GET /repos/"+rulesRepoEvent+"/installation" {
			calls = append(calls, call)
		}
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

func costTreePathEvent(commit, directory string) string {
	return "/repos/" + rulesRepoEvent + "/git/trees/" + commit + ":" + directory
}

var costRateReadingEvent = []string{"GET /app", "GET /app/installations"}

type costReadEvent struct {
	issue, body, logged string
	calls               int
}

type costBuildEvent struct {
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
	b.server = startRulesServerEvent(t)
	b.steps = &costStepsEvent{github: b.server.github}
	b.reads = map[string]costReadEvent{}
	b.steps.during(costStepFixtureEvent, func() { b.fixture(t) })
	b.restart(t)
	b.steps.during(costStepImportEvent, func() { b.server.sync(t, costProjectEvent, costCommitBeforeEvent) })
	b.steps.during(costStepSettleEvent, func() { b.deliver(t) })
	b.loadDocuments(t)
	b.readBatch(t, costStepFirstReadsEvent,
		costReadSpecEvent{costStepProvedEvent, b.proved, ""},
		costReadSpecEvent{costStepNoneEvent, b.none, ""},
		costReadSpecEvent{costStepProvedAtEvent, b.proved, costReadAtEvent.commit()},
		costReadSpecEvent{costStepNoneAtEvent, b.none, costRecordedCommitEvent},
		costReadSpecEvent{costStepFallbackEvent, b.fallback, ""},
		costReadSpecEvent{costStepUnmarkedOneEvent, b.unmarked[0], ""},
		costReadSpecEvent{costStepUnmarkedManyEvent, b.unmarked[1], ""},
		costReadSpecEvent{costStepSettingEvent, b.setting, ""},
		costReadSpecEvent{costStepFifthFirstEvent, b.fifth, ""},
		costReadSpecEvent{costStepSixthFirstEvent, b.sixth, ""},
	)
	b.steps.during(costStepFifthDelivered, func() { b.deliverFifth(t) })
	b.steps.during(costStepSixthDelivered, func() { b.deliverSixth(t) })
	b.readBatch(t, costStepLaterReadsEvent,
		costReadSpecEvent{costStepFifthSecondEvent, b.fifth, ""},
		costReadSpecEvent{costStepSixthSecondEvent, b.sixth, ""},
	)
	b.server.github.setMain(costCommitMovedEvent, costChecksFileEvent)
	b.steps.during(costStepMovedEvent, func() { b.server.sync(t, costProjectEvent, costCommitMovedEvent) })
	for _, name := range rulesBackgroundLeasesEvent {
		if held, err := duty.LeaseHeld(testwait.Context(t), b.server.database.Pool, name); err != nil || !held {
			t.Errorf("the lease %s reads held %t (%v) at the run's end, want held by the test", name, held, err)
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
		NATSURL: s.natsURL, SkipProvision: true, Env: env, SigningKey: rulesSigningKeyEvent,
	})
	logOutputOnFailureEvent(t, "the second envoy-dispatch", s.process)
	s.process.waitHealthy(t)
	testwait.Until(t, "the rate reading to ask for "+strings.Join(costRateReadingEvent, " and ")+
		" and the architecture import's pass at its start to be skipped", func() (string, bool) {
		var calls []string
		for _, served := range s.github.served()[since:] {
			calls = append(calls, costRequestOfEvent("", served).call())
		}
		read := slices.Contains(calls, costRateReadingEvent[0]) && slices.Contains(calls, costRateReadingEvent[1])
		imported := slices.ContainsFunc(calls, func(call string) bool { return !slices.Contains(costRateReadingEvent, call) })
		skipped := s.process.loggedLine(logLine("dispatch duty: leased pass skipped", "lease", "architecture-import"))
		return strings.Join(calls, ", "), read && (skipped || imported)
	})
}

func (b *costBuildEvent) deliver(t *testing.T) {
	t.Helper()
	listener := b.server.listener
	for _, head := range costProvedHeadsEvent {
		listener.sendWholeHead(t, rulesRepoEvent, head.commit(), head.number, head.checkRuns(), head.workflowRuns()...)
	}
	fifth := costFifthEvent
	listener.sendCheckRuns(t, rulesRepoEvent, fifth.commit(), fifth.number, fifth.checkRuns()...)
	listener.sendWorkflowRuns(t, rulesRepoEvent, fifth.commit(), fifth.number, fifth.otherWorkflowRun())
	for _, suite := range rulesSuitesOf(fifth.checkRuns()) {
		listener.sendCheckSuite(t, rulesRepoEvent, fifth.commit(), fifth.number, suite)
	}
	for _, at := range costSettingHeadsEvent {
		listener.sendWholeHead(t, rulesRepoEvent, at.commit(), at.number, at.runsOf(at.namedSuite()), at.namedWorkflowRun())
	}
	listener.sendWholeHead(t, rulesRepoEvent, costFallbackEvent.commit(), costFallbackEvent.number,
		costFallbackEvent.checkRuns(), costFallbackEvent.workflowRuns()...)
	for _, head := range costUnmarkedEvent {
		listener.sendWholeHead(t, rulesRepoEvent, head.commit(), head.number, head.checkRuns(), head.workflowRuns()...)
	}
	listener.awaitCIApplied(t)
	for _, head := range costProvedHeadsEvent {
		_, stored := head.verdict()
		b.requireStored(t, b.proved, head, "c-build", stored, head.named)
		b.requireStored(t, b.proved, head, "c-lint", "yes", "success")
	}
	for _, at := range costSettingHeadsEvent {
		b.requireStored(t, b.setting, at, "c-build", "yes", "success")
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
	wake := b.server.checkStateRetryWake(t)
	testwait.Until(t, fmt.Sprintf("the stored state of %s of %s at %s to read %s (%s)", check, issue, head.commit(), state, ciCase), func() (string, bool) {
		var stored, storedCase string
		err := b.server.database.Pool.QueryRow(testwait.Context(t), `
			select state, ci_case from check_states
			where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = $4`,
			issue, rulesRepoEvent, head.commit(), check).Scan(&stored, &storedCase)
		ready := err == nil && stored == state && storedCase == ciCase
		if !ready {
			wake(issue)
		}
		return fmt.Sprintf("%s (%s), %v", stored, storedCase, err), ready
	})
}

func (b *costBuildEvent) loadDocuments(t *testing.T) {
	t.Helper()
	for _, issue := range append([]string{b.proved, b.none, b.fallback, b.setting}, b.unmarked...) {
		b.server.process.call(t, http.MethodGet, "/api/v1/issues/"+issue+"/artifacts/verification.md/text", "", http.StatusOK)
	}
}

type costReadSpecEvent struct {
	step, issue, at string
}

func (b *costBuildEvent) readBatch(t *testing.T, batch string, specs ...costReadSpecEvent) {
	t.Helper()
	type response struct {
		answer httpAnswer
		err    error
	}
	answers := make([]response, len(specs))
	first := len(b.reads)
	before := len(b.server.process.Output.String())
	b.steps.during(batch, func() {
		b.server.listener.observeResults(t, func() {
			var reads sync.WaitGroup
			for index, spec := range specs {
				reads.Go(func() {
					header := asUser(fmt.Sprintf("caller-not-seen-before-%d", first+index))
					header.Set("User-Agent", fmt.Sprintf("results-rules-cost/%d", first+index))
					target := "/api/v1/issues/" + spec.issue + "/results"
					if spec.at != "" {
						target += "?at=" + spec.at
					}
					answers[index].answer, answers[index].err = b.server.process.trySend(http.MethodGet, target, "", header)
				})
			}
			reads.Wait()
		})
	})
	for index, spec := range specs {
		got := answers[index]
		if got.err != nil || got.answer.status != http.StatusOK {
			t.Fatalf("%s answered %s: %v", spec.step, got.answer, got.err)
		}
		userAgent := fmt.Sprintf("results-rules-cost/%d", first+index)
		line := (&e2eServer{process: b.server.process}).requestLineOf(t, userAgent)
		calls, err := strconv.Atoi(line["db_calls"])
		if err != nil {
			t.Fatalf("the request line of %s holds db_calls %q: %v", spec.step, line["db_calls"], err)
		}
		logged := b.server.process.Output.String()[before:]
		b.reads[spec.step] = costReadEvent{issue: spec.issue, body: string(got.answer.body), logged: logged, calls: calls}
	}
}

func (b *costBuildEvent) requireRan(t *testing.T) {
	t.Helper()
	if !b.ran {
		t.Fatal("the run did not reach its last step, so this step has nothing of it to read")
	}
}

// costStatementsEvent is the most database operations each marked read may make in event serving: as
// many for three checks as for one.
var costStatementsEvent = map[string]int{
	costStepProvedEvent:       48,
	costStepProvedAtEvent:     48,
	costStepNoneEvent:         11,
	costStepNoneAtEvent:       9,
	costStepSettingEvent:      30,
	costStepFallbackEvent:     24,
	costStepUnmarkedOneEvent:  25,
	costStepUnmarkedManyEvent: 25,
}

// In event serving the results read and the check states settler read CI evidence from Dispatch's CI
// record alone: a marked read sends GitHub no request, for CI or anything else, and stays within its
// database operations; no settle and no CI delivery's intake asks GitHub anything; a head whose
// record lacks a workflow run reads unread (read_failed), naming it, until its webhook arrives; and a
// merged pull request's final head reads unread while its record holds no row and decides once its
// webhooks are stored.
func TestResultsRulesCostNoRequestAndOneStatementInEventMode(t *testing.T) {
	t.Parallel()
	head := &costBuildEvent{}
	t.Run("the server runs on a database of its own with the fixture, behind the leases "+strings.Join(rulesBackgroundLeasesEvent, ", "), head.run)

	t.Run("no marked read makes more database operations than its limit", func(t *testing.T) {
		head.requireRan(t)
		for step, most := range costStatementsEvent {
			if read := head.reads[step]; read.calls > most {
				t.Errorf("%s: db_calls are %d, want at most %d\nthe server logged during the read:\n%s\nthe loopback GitHub answered: %v",
					step, read.calls, most, read.logged, head.steps.of(step))
			}
		}
	})

	t.Run("each answer carries its checks' verdicts", func(t *testing.T) {
		head.requireRan(t)
		newest := costProvedHeadsEvent[len(costProvedHeadsEvent)-1]
		proved := head.reads[costStepProvedEvent].body
		build := rulesChecksEvent(t, proved, "checks", "c-build")
		requireCIEvent(t, build, "fail", "failure", newest.commit(), costDerivedEvent(newest.namedBuild()))
		lint := rulesChecksEvent(t, proved, "checks", "c-lint")
		requireCIEvent(t, lint, "pass", "success", newest.commit(), costDerivedEvent(newest.laterLint()))
		for _, at := range costProvedHeadsEvent {
			verdict, _ := at.verdict()
			requireDerivedEvent(t, build, costDerivedEvent(at.namedBuild()), verdict, rulesActionsAppSlugEvent)
			requireDerivedEvent(t, lint, costDerivedEvent(at.laterLint()), "pass", rulesActionsAppSlugEvent)
		}
		provedAt := head.reads[costStepProvedAtEvent].body
		buildAt := rulesChecksEvent(t, provedAt, "checks", "c-build")
		requireCIEvent(t, buildAt, "pass", "success", costReadAtEvent.commit(), costDerivedEvent(costReadAtEvent.namedBuild()))
		requireDerivedEvent(t, buildAt, costDerivedEvent(costReadAtEvent.namedBuild()), "pass", rulesActionsAppSlugEvent)
		lintAt := rulesChecksEvent(t, provedAt, "checks", "c-lint")
		requireCIEvent(t, lintAt, "pass", "success", costReadAtEvent.commit(), costDerivedEvent(costReadAtEvent.laterLint()))
		requireDerivedEvent(t, lintAt, costDerivedEvent(costReadAtEvent.laterLint()), "pass", rulesActionsAppSlugEvent)
		for _, step := range []string{costStepNoneEvent, costStepNoneAtEvent} {
			docs := rulesChecksEvent(t, head.reads[step].body, "checks", "c-docs")
			if docs.CI != nil || len(docs.Results) != 1 || docs.Results[0].Verdict != "pass" || docs.Results[0].NegativeControl != rulesNegativeControlEvent {
				t.Errorf("%s: check c-docs carries ci %+v and results %+v, want no ci and the one pass recorded, naming its negative control", step, docs.CI, docs.Results)
			}
		}
	})

	t.Run("the read loads the matching fixture result and the loaded marker vetoes fallback without a verdict", func(t *testing.T) {
		head.requireRan(t)
		check := rulesChecksEvent(t, head.reads[costStepFallbackEvent].body, "checks", "c-build")
		if !slices.ContainsFunc(check.Results, func(result rulesResultEvent) bool {
			return result.ID == head.fallbackResult && result.Verdict == "pass" && result.NegativeControl == rulesNegativeControlEvent
		}) {
			t.Errorf("the read did not load its matching fallback result %s: %+v", head.fallbackResult, check.Results)
		}
		if check.CI == nil || check.CI.State != "unread" || check.CI.Commit != costFallbackEvent.commit() || check.CI.Result != "" {
			t.Errorf("the loaded marker created a verdict or failed to veto fallback: %+v", check.CI)
		}
		requireDetailEvent(t, check, "superseded the agent's result")
		if state, found := rulesSubjectStateEvent(check, costFallbackEvent.commit()); !found || state.Answer != "unknown" {
			t.Errorf("the loaded marker's subject reads %+v (found %t), want unknown", state, found)
		}
	})

	t.Run("canonical configured-App skipped fallbacks count without markers at one and several checks", func(t *testing.T) {
		head.requireRan(t)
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
		}
	})

	t.Run("during each marked read the loopback GitHub answers nothing, for CI or anything else", func(t *testing.T) {
		head.requireRan(t)
		for _, step := range costHeadReads {
			if _, ok := head.reads[step]; !ok {
				t.Errorf("%s: missing marked read", step)
			}
		}
		for _, step := range []string{costStepFirstReadsEvent, costStepLaterReadsEvent} {
			if requests := head.steps.of(step); len(requests) != 0 {
				t.Errorf("%s: the loopback GitHub answered %v, want nothing", step, requests)
			}
		}
	})

	t.Run("the fifth head reads unread (read_failed) in the results read, naming the workflow run its record lacks, until that workflow_run is delivered, then decides", func(t *testing.T) {
		head.requireRan(t)
		fifth := costFifthEvent
		first := rulesChecksEvent(t, head.reads[costStepFifthFirstEvent].body, "checks", "c-build")
		requireCIEvent(t, first, "unread", "read_failed", fifth.commit(), "")
		requireDetailEvent(t, first, fmt.Sprintf("the record holds no workflow run of check suite %d, a GitHub Actions suite", fifth.namedSuite()))
		second := rulesChecksEvent(t, head.reads[costStepFifthSecondEvent].body, "checks", "c-build")
		requireCIEvent(t, second, "pass", "success", fifth.commit(), costDerivedEvent(fifth.namedBuild()))
	})

	t.Run("the sixth head, a merged pull request's final head, reads both its checks unread (read_failed) while its record holds no row, and decides both once its webhooks are stored", func(t *testing.T) {
		head.requireRan(t)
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
		head.requireRan(t)
		for _, step := range []string{costStepSettleEvent, costStepFifthDelivered, costStepSixthDelivered} {
			if requests := head.steps.of(step); len(requests) != 0 {
				t.Errorf("%s: the loopback GitHub answered %v, want nothing", step, requests)
			}
		}
	})

	t.Run("outside the test's steps the loopback GitHub answered only the rate reading's GET /app and GET /app/installations", func(t *testing.T) {
		head.requireRan(t)
		for _, request := range head.steps.of("") {
			if !slices.Contains(costRateReadingEvent, request.call()) {
				t.Errorf("the loopback GitHub answered %s", request)
			}
		}
	})

	t.Run("the first import reads the repository once for its default branch and the map file's blob once, and the import of the moved head lists .dispatch once, with no read of the repository and no blob read", func(t *testing.T) {
		head.requireRan(t)
		first := head.steps.of(costStepImportEvent)
		if read := costCountEvent(first, "/repos/"+rulesRepoEvent); read != 1 {
			t.Errorf("%s: read the repository %d times, want once for its default branch", costStepImportEvent, read)
		}
		if read := costPrefixedEvent(first, "/repos/"+rulesRepoEvent+"/git/blobs/"); read != 1 {
			t.Errorf("%s: read %d blobs, want the map file's once", costStepImportEvent, read)
		}
		want := []string{"GET /repos/" + rulesRepoEvent + "/commits/main", "GET " + costTreePathEvent(costCommitMovedEvent, ".dispatch")}
		if got := costReadsEvent(head.steps.of(costStepMovedEvent)); !slices.Equal(got, want) {
			t.Errorf("%s: the loopback GitHub answered %q, want %q", costStepMovedEvent, got, want)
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
