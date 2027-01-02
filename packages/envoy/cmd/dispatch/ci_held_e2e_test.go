//go:build e2e

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// Two servers, because a pass of the repair can bring the event that the loop for re-runs is to bring, and the
// loop the one that a pass is to bring. The first runs a pass at its start and the next one up to a day later: at
// the ordinary 5 minutes the first tick falls at any moment of them. On the second the test holds the loop's lease.
// The record of the older listener is what such a listener wrote of the same messages: it stores no end of an attempt.
func TestAHeldHeadGetsItsEventWithoutThePolling(t *testing.T) {
	t.Parallel()
	t.Run("the loop alone", func(t *testing.T) {
		t.Parallel()
		s := startHeldServer(t, "held-loop", false)
		t.Run("only the failed jobs run again", func(t *testing.T) {
			t.Parallel()
			h := newHeldHead(t, s, 201)
			sent, event, by := h.onlyTheFailedJobsRunAgain(false)
			if took := event.at.Sub(sent); took > time.Minute || by.passes != 0 || by.loop == 0 {
				t.Fatalf("the event came %s after the attempt's last message, with %d passes and %d requests of the loop between, want a minute at most, no pass and a read of the loop",
					took, by.passes, by.loop)
			}
		})
		t.Run("the first attempt's completion comes late", func(t *testing.T) {
			t.Parallel()
			newHeldHead(t, s, 202).aLateCompletion(newHeldHead(t, s, 203))
		})
		t.Run("the pull request opens in the middle of a run", func(t *testing.T) {
			t.Parallel()
			newUnopenedHead(t, s, 204).opensInTheMiddleOfARun()
		})
	})
	t.Run("the passes alone", func(t *testing.T) {
		t.Parallel()
		const older = 214
		s := startHeldServer(t, "held-passes", true, older)
		for i, row := range []struct {
			name    string
			endLost bool
		}{
			{"only the failed jobs run again", false},
			{"and the end of one check run is lost", true},
		} {
			t.Run(row.name, func(t *testing.T) {
				h := newHeldHead(t, s, 211+i)
				_, event, by := h.onlyTheFailedJobsRunAgain(row.endLost)
				waited := event.at.Sub(h.lastAnswer())
				t.Logf("%d passes began until the event, which came %s after the last answer", by.passes, waited)
				if by.passes == 0 || by.passes > 2 || by.loop != 0 {
					t.Fatalf("%d passes began and the loop recorded %d requests until the event, which came %s after the last answer, want one or two passes and no loop", by.passes, by.loop, waited)
				}
			})
		}
		t.Run("only the listener holds the commit", func(t *testing.T) {
			t.Parallel()
			newHeldHead(t, s, 213).onlyTheListenerHoldsIt()
		})
		t.Run("an older listener recorded the re-run", func(t *testing.T) {
			t.Parallel()
			h := s.older[older].in(t)
			h.awaitEvent(1, "the re-run that an older listener recorded", 3, 0)
			h.wantOneWholeRead()
		})
	})
}

type heldServer struct {
	*bootReadsServer
	mu        sync.Mutex
	questions map[string]int
	older     map[int]*heldHead
}

func startHeldServer(t *testing.T, name string, passesAlone bool, older ...int) *heldServer {
	t.Helper()
	s := &heldServer{bootReadsServer: newBootReadsServer(t, []string{productionGitHubLoopsFile}), questions: map[string]int{}, older: map[int]*heldHead{}}
	s.github.suitesOf = func(sha string) []any {
		s.mu.Lock()
		s.questions[sha]++
		s.mu.Unlock()
		return s.suitesOf(sha)
	}
	if passesAlone {
		holdHeldReads(t, s.database.Pool)
	} else {
		s.env["DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL"] = (24 * time.Hour).String()
	}
	process := s.start(name)
	bootReadsAwaitBound(t, s.lane.js, s.database.Pool)
	bootReadsLaneControl(t, s.binary, s.database.Pool, s.databaseURL, s.natsURL, contracts.LaneActivate, 1, name)
	if _, err := s.database.Pool.Exec(t.Context(), `update ci_lane_controls set recorded_at = $1`, cieventstest.LaneActivatedAt); err != nil {
		t.Fatalf("put the lane's activation before every fact of the test: %v", err)
	}
	for _, number := range older {
		s.older[number] = newHeldHead(t, s, number)
		s.older[number].recordedByAnOlderListener()
	}
	s.listener = startRulesListenerFromEvent(t, s.natsURL, "", name, "ENVOY_CI_DEBOUNCE=1s")
	for _, h := range s.older {
		h.awaitRequest()
	}
	cieventstest.ServeForTest(t, s.database.Pool)
	testwait.Until(t, "the first count of GitHub's limits", func() (string, bool) {
		return "no such line yet", process.loggedLine(logLine("github_rate_reading"))
	})
	return s
}

func holdHeldReads(t *testing.T, pool *store.Pool) {
	t.Helper()
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("take a connection for the lease of the loop for re-runs: %v", err)
	}
	if _, err := conn.Exec(t.Context(), `select pg_advisory_lock($1, hashtext($2))`, advisorystore.LeaseNamespace, cievents.HeldReadsLease); err != nil {
		t.Fatalf("take the lease of the loop for re-runs: %v", err)
	}
	t.Cleanup(func() {
		if err := duty.FreeSessionLock(conn, `select pg_advisory_unlock($1, hashtext($2))`, advisorystore.LeaseNamespace, cievents.HeldReadsLease); err != nil {
			t.Errorf("give the lease of the loop for re-runs back: %v", err)
		}
	})
}

type heldHead struct {
	t               *testing.T
	s               *heldServer
	number          int
	sha, issue      string
	suite, workflow int64
	now             time.Time
	events          *heldEvents
	whole           []string
	opened          bool
}

func (h heldHead) in(t *testing.T) *heldHead {
	h.t = t
	return &h
}

type heldEvent struct {
	at      time.Time
	summary cistore.Summary
}

type heldEvents struct {
	mu   sync.Mutex
	came []heldEvent
	bad  []string
}

func (e *heldEvents) take(msg *nats.Msg) {
	event, err := decodeHeldEvent(msg)
	e.mu.Lock()
	defer e.mu.Unlock()
	if err != nil {
		e.bad = append(e.bad, fmt.Sprintf("%v: %s", err, msg.Data))
		return
	}
	e.came = append(e.came, event)
}

func decodeHeldEvent(msg *nats.Msg) (event heldEvent, err error) {
	metadata, err := msg.Metadata()
	if err != nil {
		return event, err
	}
	var envelope contracts.Envelope
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		return event, err
	}
	event.at = metadata.Timestamp
	return event, json.Unmarshal([]byte(envelope.Payload), &event.summary)
}

func (e *heldEvents) all() ([]heldEvent, []string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.came), slices.Clone(e.bad)
}

func newHeldHead(t *testing.T, s *heldServer, number int) *heldHead {
	t.Helper()
	h := newUnopenedHead(t, s, number)
	h.opens()
	return h
}

func newUnopenedHead(t *testing.T, s *heldServer, number int) *heldHead {
	t.Helper()
	base := int64(number) * 1_000_000
	h := &heldHead{t: t, s: s, number: number, sha: strings.Repeat(fmt.Sprintf("%08x", number), 5), issue: fmt.Sprintf("%s-%d", bootReadsProject, number),
		suite: base + 1, workflow: base + 2, now: time.Now().UTC().Truncate(time.Second), events: &heldEvents{}}
	ctx := testwait.Context(t)
	if _, err := s.database.Pool.Exec(ctx, `insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, $3, 'A held head', '{"kind":"user","id":"alice"}', $4)`, h.issue, bootReadsProject, number, fmt.Sprintf("a%d", number)); err != nil {
		t.Fatalf("seed the issue %s: %v", h.issue, err)
	}
	subject := contracts.GithubSubject(bootReadsOwner, bootReadsName, fmt.Sprintf("pr.%d.checks", number))
	sub, err := s.lane.js.Subscribe(subject, h.events.take, nats.OrderedConsumer(), nats.DeliverAll())
	if err != nil {
		t.Fatalf("follow %s: %v", subject, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	return h
}

func (h *heldHead) opens() {
	h.t.Helper()
	if _, err := h.s.database.Pool.Exec(testwait.Context(h.t), `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, title,
		url, event_at, checked_at, attribution_rule) values ($1, $2, $3, 'feature', 'main', 'open', $4, $5, $6, now(), now(), $7)`,
		bootReadsRepo, h.number, h.sha, h.issue, h.issue+": A held head", fmt.Sprintf("https://github.com/%s/pull/%d", bootReadsRepo, h.number),
		delivery.AttributionRuleVersion); err != nil {
		h.t.Fatalf("seed the pull request #%d: %v", h.number, err)
	}
	h.opened = true
}

func (h *heldHead) ago(seconds int) time.Time {
	return h.now.Add(-time.Duration(seconds) * time.Second)
}

func (h *heldHead) pulls() []any {
	if !h.opened {
		return []any{}
	}
	return []any{map[string]any{"number": h.number}}
}

func (h *heldHead) run(attempt, n int, name string, started, completed time.Time, conclusion string) map[string]any {
	run := bootReadsRunObject(h.sha, h.suite+int64(attempt*100+n), h.suite, h.workflow, name, started, completed, conclusion)
	run["check_suite"], run["pull_requests"] = map[string]any{"id": h.suite, "created_at": bootReadsGitHubTime(h.ago(300))}, h.pulls()
	return run
}

func (h *heldHead) workflowRun(attempt int, started, updated time.Time, conclusion string) map[string]any {
	run := bootReadsWorkflowRunObject(h.sha, h.workflow, h.suite, attempt, conclusion, started, updated)
	if run["pull_requests"] = h.pulls(); conclusion == "" {
		run["status"], run["conclusion"] = "in_progress", nil
	}
	return run
}

func (h *heldHead) suiteEnd(count int, updated time.Time, conclusion string) map[string]any {
	return bootReadsSuiteObject(h.sha, h.number, h.suite, count, conclusion, h.ago(300), updated)
}

func (h *heldHead) job(attempt int, run map[string]any) map[string]any {
	job := map[string]any{"run_id": h.workflow, "run_attempt": attempt, "workflow_name": "CI", "head_sha": h.sha}
	for _, field := range []string{"id", "name", "status", "conclusion", "started_at", "completed_at", "html_url"} {
		job[field] = run[field]
	}
	return job
}

func heldDelivery(kind string, object map[string]any) map[string]any {
	action := "completed"
	if object["status"] != "completed" {
		action = "in_progress"
		if kind == contracts.GithubCheckRun {
			action = "created"
		}
	}
	return map[string]any{"action": action, kind: object, "repository": bootReadsRepository()}
}

func (h *heldHead) tell(kind string, object map[string]any) {
	h.t.Helper()
	h.s.listener.sendGitHubWebhook(h.t, kind, heldDelivery(kind, object))
}

func (h *heldHead) tellRuns(attempt int, runs ...map[string]any) {
	h.t.Helper()
	for _, run := range runs {
		h.tell(contracts.GithubCheckRun, run)
		h.tell(contracts.GithubWorkflowJob, h.job(attempt, run))
	}
}

func (h *heldHead) lists(path string, member string, objects ...map[string]any) string {
	h.s.github.set(path, map[string]any{"total_count": len(objects), member: objects})
	return path
}

func (h *heldHead) suiteList(runs ...map[string]any) string {
	return h.lists(fmt.Sprintf("%s/check-suites/%d/check-runs?filter=latest&page=1&per_page=100", bootReadsRepoPath, h.suite), "check_runs", runs...)
}

func (h *heldHead) asked(path string) (times int) {
	for _, request := range h.s.github.counter.Requests() {
		if request.Path+"?"+request.Query == path {
			times++
		}
	}
	return times
}

func (h *heldHead) awaitEvent(n int, what string, passed, failed int) heldEvent {
	h.t.Helper()
	var came []heldEvent
	testwait.Until(h.t, "the event of "+what, func() (string, bool) {
		var bad []string
		came, bad = h.events.all()
		record, _, _, err := h.record()
		return fmt.Sprintf("%d events, want %d; unread %q; the record %+v (%v)", len(came), n, bad, record, err), len(came) >= n
	})
	h.awaitQuiet()
	came, bad := h.events.all()
	if len(came) != n || len(bad) != 0 {
		h.t.Fatalf("%d events came by the end of %s, want %d; unread %q: %+v", len(came), what, n, bad, came)
	}
	event := came[n-1]
	if s := event.summary; s.SHA != h.sha || s.Passed.Count != passed || s.Failed.Count != failed ||
		s.Running.Count+s.Queued.Count+s.Cancelled.Count+s.Skipped.Count != 0 {
		h.t.Fatalf("the event of %s is %+v, want %d passed and %d failed", what, s, passed, failed)
	}
	return event
}

func (h *heldHead) awaitQuiet() {
	h.t.Helper()
	testnats.AwaitConsumed(h.t, h.s.lane.js, testnatsstream.NotificationsStream, bus.ListenerCIRepairsDurable, "the listener to take Dispatch's answers")
	testwait.Until(h.t, "the listener to have said all of its record", func() (string, bool) {
		record, _, _, err := h.record()
		return fmt.Sprintf("%+v (%v)", record, err), err == nil && record.SettledEmitted
	})
}

func (h *heldHead) record() (state cistore.State, kv nats.KeyValue, revision uint64, err error) {
	if kv, err = h.s.lane.js.KeyValue(bus.CIStateBucket); err != nil {
		return state, nil, 0, fmt.Errorf("open the listener's bucket: %w", err)
	}
	entry, err := kv.Get(h.recordKey())
	if err != nil {
		return state, nil, 0, fmt.Errorf("read the listener's record of #%d: %w", h.number, err)
	}
	return state, kv, entry.Revision(), json.Unmarshal(entry.Value(), &state)
}

func (h *heldHead) recordKey() string {
	return cistore.Key(bootReadsOwner, bootReadsName, fmt.Sprint(h.number), h.sha)
}

func (h *heldHead) lastAnswer() time.Time {
	h.t.Helper()
	state, _, _, err := h.record()
	if err != nil {
		h.t.Fatal(err)
	}
	return time.UnixMilli(state.LastEventAt)
}

type repairSends struct{ passes, loop int }

func (h *heldHead) recorded() (r repairSends) {
	h.t.Helper()
	if err := h.s.database.Pool.QueryRow(h.t.Context(), `select coalesce(sum(used) filter (where share = 'ci-repair-passes'), 0),
			coalesce(sum(used) filter (where share = 'ci-repair-held-reads'), 0)
		from github_send_allowances`).Scan(&r.passes, &r.loop); err != nil {
		h.t.Fatalf("read what the repair recorded: %v", err)
	}
	return r
}

func (h *heldHead) recordedSince(before repairSends) repairSends {
	h.t.Helper()
	now := h.recorded()
	return repairSends{now.passes - before.passes, now.loop - before.loop}
}

func (h *heldHead) attempts() (first, second []map[string]any) {
	lint := h.run(1, 1, "lint", h.ago(300), h.ago(280), "success")
	kept := maps.Clone(lint)
	kept["id"] = h.suite + 201
	first = []map[string]any{lint, h.run(1, 2, "unit", h.ago(300), h.ago(270), "failure"), h.run(1, 3, "build", h.ago(300), h.ago(260), "failure")}
	return first, []map[string]any{kept, h.run(2, 2, "unit", h.ago(100), h.ago(60), "success"), h.run(2, 3, "build", h.ago(100), h.ago(50), "success")}
}

func (h *heldHead) onlyTheFailedJobsRunAgain(endLost bool) (sent time.Time, event heldEvent, by repairSends) {
	h.t.Helper()
	first, second := h.attempts()
	h.tell(contracts.GithubWorkflowRun, h.workflowRun(1, h.ago(300), h.ago(300), ""))
	h.tellRuns(1, first...)
	h.tell(contracts.GithubWorkflowRun, h.workflowRun(1, h.ago(300), h.ago(250), "failure"))
	h.tell(contracts.GithubCheckSuite, h.suiteEnd(3, h.ago(250), "failure"))
	h.awaitEvent(1, "attempt 1", 1, 2)

	list := h.suiteList(second...)
	for _, run := range second {
		h.s.github.set(fmt.Sprintf("%s/check-runs/%d", bootReadsRepoPath, run["id"]), run)
	}
	h.tell(contracts.GithubWorkflowRun, h.workflowRun(2, h.ago(100), h.ago(100), ""))
	h.tellRuns(2, h.run(2, 2, "unit", h.ago(100), time.Time{}, ""), h.run(2, 3, "build", h.ago(100), time.Time{}, ""))
	h.tellRuns(2, second[1])
	if !endLost {
		h.tellRuns(2, second[2])
	}
	h.tell(contracts.GithubWorkflowRun, h.workflowRun(2, h.ago(100), h.ago(40), "success"))
	before := h.recorded()
	sent = time.Now()
	h.tell(contracts.GithubCheckSuite, h.suiteEnd(3, h.ago(40), "success"))
	event = h.awaitEvent(2, "attempt 2", 3, 0)
	by = h.recordedSince(before)
	if got := h.asked(list); got != 1 && !endLost {
		h.t.Fatalf("GitHub was asked %d times for the suite's runs, want once", got)
	}
	return sent, event, by
}

func (h *heldHead) onlyTheListenerHoldsIt() {
	t, s := h.t, h.s
	t.Helper()
	unit := h.run(1, 1, "unit", h.ago(100), h.ago(60), "success")
	end, suite := h.workflowRun(1, h.ago(100), h.ago(50), "success"), h.suiteEnd(1, h.ago(50), "success")
	h.tell(contracts.GithubWorkflowRun, h.workflowRun(1, h.ago(100), h.ago(100), ""))
	h.tellRuns(1, h.run(1, 1, "unit", h.ago(100), time.Time{}, ""))

	lane := &bootReadsLane{t: t, js: s.lane.js, stream: cievidence.CopiesStream, sent: h.number * 1000}
	lane.checkRun("completed", unit)
	lane.workflowJob(h.job(1, unit))
	lane.workflowRun(end)
	lane.awaitApplied(lane.checkSuite(suite))
	h.wholeLists(end, suite, unit)
	if came, _ := h.events.all(); len(came) != 0 {
		t.Fatalf("%d events came of a run that the listener holds as not ended", len(came))
	}
	h.setLastEventBack(10*time.Minute + time.Second)

	h.awaitEvent(1, "the commit that only the listener held", 1, 0)
	h.wantOneWholeRead()
}

func (h *heldHead) opensInTheMiddleOfARun() {
	t := h.t
	t.Helper()
	h.tell(contracts.GithubWorkflowRun, h.workflowRun(1, h.ago(100), h.ago(100), ""))
	h.tellRuns(1, h.run(1, 1, "lint", h.ago(100), h.ago(80), "success"))
	h.opens()
	lint, unit := h.run(1, 1, "lint", h.ago(100), h.ago(80), "success"), h.run(1, 2, "unit", h.ago(100), h.ago(60), "success")
	end, suite := h.workflowRun(1, h.ago(100), h.ago(50), "success"), h.suiteEnd(2, h.ago(50), "success")
	h.wholeLists(end, suite, lint, unit)
	h.tellRuns(1, unit)
	h.tell(contracts.GithubWorkflowRun, end)
	before := h.recorded()
	h.tell(contracts.GithubCheckSuite, suite)

	h.s.listener.awaitCIApplied(t)
	head, err := cievents.Read(t.Context(), h.s.database.Pool, bootReadsRepo, h.sha)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, run := range head.Runs {
		names = append(names, run.Name)
	}
	slices.Sort(names)
	if read := h.asked(h.whole[0]); read != 0 || !head.Whole() || !slices.Equal(names, []string{"lint", "unit"}) {
		t.Fatalf("after %d reads Dispatch's own record is whole %t and holds %v, want it whole with both jobs before any read: %+v", read, head.Whole(), names, head.Missing)
	}

	quiet := time.Now()
	h.setLastEventBack(10*time.Minute + time.Second)
	event := h.awaitEvent(1, "the run in which the pull request was opened", 2, 0)
	by := h.recordedSince(before)
	if took := event.at.Sub(quiet); took > time.Minute || by.passes != 0 || by.loop == 0 {
		t.Fatalf("the event came %s after the listener could ask, with %d passes and %d requests of the loop between, want a minute at most, no pass and a read of the loop", took, by.passes, by.loop)
	}
	for _, path := range h.whole {
		if n := h.asked(path); n != 1 {
			t.Errorf("GitHub was asked %d times for %s, want once", n, path)
		}
	}
}

func (h *heldHead) wholeLists(run, suite map[string]any, runs ...map[string]any) {
	h.whole = []string{
		h.lists(fmt.Sprintf("%s/actions/runs?head_sha=%s&page=1&per_page=100", bootReadsRepoPath, h.sha), "workflow_runs", run),
		h.lists(fmt.Sprintf("%s/commits/%s/check-suites?page=1&per_page=100", bootReadsRepoPath, h.sha), "check_suites", suite),
		h.lists(fmt.Sprintf("%s/commits/%s/check-runs?filter=latest&page=1&per_page=100", bootReadsRepoPath, h.sha), "check_runs", runs...),
	}
}

func (h *heldHead) wantOneWholeRead() {
	h.t.Helper()
	var asked []int
	for _, path := range h.whole {
		asked = append(asked, h.asked(path))
	}
	if n := h.questioned(); n != 1 || !slices.Equal(asked, []int{1, 1, 1}) {
		h.t.Fatalf("Dispatch asked %d questions about the commit and for its lists %v times, want one question and one whole read:\n%s", n, asked, strings.Join(h.whole, "\n"))
	}
	for _, request := range h.s.github.counter.Requests() {
		if request.UserAgent == ciRepairUserAgent && (strings.HasPrefix(request.Path, fmt.Sprintf("%s/check-runs/%d", bootReadsRepoPath, h.number)) ||
			strings.Contains(request.Path, fmt.Sprintf("/check-suites/%d", h.suite))) {
			h.t.Errorf("Dispatch read one object of the commit beside the whole read: %s", bootReadsTarget(request))
		}
	}
}

func (h *heldHead) recordedByAnOlderListener() {
	t, s := h.t, h.s
	t.Helper()
	const age = 26 * time.Hour
	h.now = h.now.Add(-age)
	first, second := h.attempts()
	end, suite := h.workflowRun(2, h.ago(100), h.ago(40), "success"), h.suiteEnd(3, h.ago(40), "success")
	h.wholeLists(end, suite, second...)

	lane := &bootReadsLane{t: t, js: s.lane.js, stream: cievidence.CopiesStream, sent: h.number * 1000}
	lane.workflowRun(h.workflowRun(1, h.ago(300), h.ago(250), "failure"))
	lane.workflowRun(end)
	for i, runs := range [][]map[string]any{first, second} {
		for _, run := range runs {
			lane.checkRun("completed", run)
			lane.workflowJob(h.job(i+1, run))
		}
	}
	lane.awaitApplied(lane.checkSuite(suite))
	for _, table := range []string{"ci_check_runs", "ci_check_suites", "ci_workflow_runs", "ci_workflow_jobs"} {
		tag, err := s.database.Pool.Exec(t.Context(), `update `+table+` set first_stored_at = first_stored_at - $2::bigint * interval '1 second',
			first_delivery_at = first_delivery_at - $2::bigint * interval '1 second', last_delivery_at = last_delivery_at - $2::bigint * interval '1 second',
			last_message_at = last_message_at - $2::bigint * interval '1 second' where head_sha = $1`, h.sha, int64(age.Seconds()))
		if err != nil || tag.RowsAffected() == 0 {
			t.Fatalf("put the messages of %s %s back in %s: %v (%d rows)", h.sha, age, table, err, tag.RowsAffected())
		}
	}

	raw, err := os.ReadFile("testdata/ci-record-of-an-older-listener.json")
	if err != nil {
		t.Fatal(err)
	}
	recorded := time.Date(2026, time.December, 30, 8, 0, 0, 0, time.UTC)
	raw = regexp.MustCompile(`2026-12-30T\d\d:\d\d:\d\dZ`).ReplaceAllFunc(raw, func(at []byte) []byte {
		was, err := time.Parse(time.RFC3339, string(at))
		if err != nil {
			t.Fatal(err)
		}
		return []byte(bootReadsGitHubTime(was.Add(h.now.Sub(recorded))))
	})
	raw = regexp.MustCompile(`("(?:last_event_at|webhook_at)": ?)\d+`).ReplaceAll(raw, []byte("${1}"+strconv.FormatInt(h.ago(30).UnixMilli(), 10)))
	kv, err := s.lane.js.KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatalf("open the listener's bucket: %v", err)
	}
	if _, err := kv.Create(h.recordKey(), raw); err != nil {
		t.Fatalf("store the record of an older listener: %v", err)
	}
	var state cistore.State
	testwait.Until(t, "the record of an older listener in the bucket", func() (string, bool) {
		state, _, _, err = h.record()
		return fmt.Sprint(err), err == nil
	})
	if state.SHA != h.sha || state.Number != strconv.Itoa(h.number) || state.SettledEmitted {
		t.Fatalf("the record of an older listener reads %+v, want an unsettled one of #%d at %s", state, h.number, h.sha)
	}
}

func (h *heldHead) awaitRequest() {
	h.t.Helper()
	kv, err := h.s.lane.js.KeyValue(bus.CIStateBucket)
	if err != nil {
		h.t.Fatalf("open the listener's bucket: %v", err)
	}
	testwait.Until(h.t, fmt.Sprintf("the listener to ask for a read of #%d", h.number), func() (string, bool) {
		_, err := kv.Get("read." + h.recordKey())
		return fmt.Sprint(err), err == nil
	})
}

func (h *heldHead) questioned() int {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	return h.s.questions[h.sha]
}

func (h *heldHead) setLastEventBack(by time.Duration) {
	h.t.Helper()
	testwait.Until(h.t, "the listener's record with an earlier last event", func() (string, bool) {
		state, kv, revision, err := h.record()
		if err != nil {
			return err.Error(), false
		}
		state.LastEventAt -= by.Milliseconds()
		body, err := json.Marshal(state)
		if err != nil {
			h.t.Fatalf("encode the listener's record of #%d: %v", h.number, err)
		}
		_, err = kv.Update(h.recordKey(), body, revision)
		return fmt.Sprint(err), err == nil
	})
}

func (h *heldHead) aLateCompletion(witness *heldHead) {
	t := h.t
	t.Helper()
	h.s.process.call(t, http.MethodPost, "/api/v1/issues/"+h.issue+"/artifacts",
		encodedBody(t, map[string]string{"name": "verification.md", "content": bootReadsVerification}), http.StatusCreated)
	states := h.followResults()
	turn := h.ago(60)
	green := func(n int, started time.Time) []map[string]any {
		ended := started.Add(10 * time.Second)
		return []map[string]any{h.run(n, 1, "lint", started, ended, "success"), h.run(n, 2, "setup", started, ended, "success")}
	}
	h.tell(contracts.GithubWorkflowRun, h.workflowRun(1, h.ago(100), h.ago(100), ""))
	h.tellRuns(1, green(1, h.ago(100))...)
	h.tell(contracts.GithubWorkflowRun, h.workflowRun(1, h.ago(100), turn, "success"))
	h.tell(contracts.GithubWorkflowRun, h.workflowRun(2, turn, turn, ""))
	h.tell(contracts.GithubCheckSuite, h.suiteEnd(2, turn, "success"))
	h.tellRuns(2, green(2, turn)...)
	witness.wholeAndGreen()
	if came, bad := h.events.all(); len(came)+len(bad) != 0 {
		t.Fatalf("the listener said %+v %q while attempt 2 ran, want nothing", came, bad)
	}

	ended := turn.Add(20 * time.Second)
	h.tellRuns(2, h.run(2, 3, "unit", turn.Add(10*time.Second), ended, "failure"))
	h.tell(contracts.GithubWorkflowRun, h.workflowRun(2, turn, ended, "failure"))
	h.tell(contracts.GithubCheckSuite, h.suiteEnd(3, ended, "failure"))
	h.awaitEvent(1, "attempt 2", 2, 1)
	h.s.listener.awaitCIApplied(t)
	testwait.Until(t, "the results route to say that unit failed", func() (string, bool) {
		said, _ := states()
		return fmt.Sprintf("%q", said), len(said) != 0 && strings.HasPrefix(said[len(said)-1], "fail ")
	})
	said, err := states()
	if err != nil || slices.ContainsFunc(said, func(state string) bool { return strings.HasPrefix(state, "pass ") }) {
		t.Fatalf("the results route said %q in turn (%v), want pass at no time", said, err)
	}
	t.Logf("the results route said %q in turn", said)
}

func (h *heldHead) wholeAndGreen() {
	h.t.Helper()
	h.tell(contracts.GithubWorkflowRun, h.workflowRun(1, h.ago(100), h.ago(100), ""))
	h.tellRuns(1, h.run(1, 1, "unit", h.ago(100), h.ago(60), "success"))
	h.tell(contracts.GithubWorkflowRun, h.workflowRun(1, h.ago(100), h.ago(50), "success"))
	h.tell(contracts.GithubCheckSuite, h.suiteEnd(1, h.ago(50), "success"))
	h.awaitEvent(1, "a whole attempt", 1, 0)
}

func (h *heldHead) followResults() (said func() ([]string, error)) {
	var mu sync.Mutex
	var states []string
	var failed error
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			state, err := h.resultState()
			mu.Lock()
			if failed = errors.Join(failed, err); err == nil && (len(states) == 0 || states[len(states)-1] != state) {
				states = append(states, state)
			}
			mu.Unlock()
			select {
			case <-tick.C:
			case <-stop:
				return
			}
		}
	}()
	h.t.Cleanup(func() {
		close(stop)
		<-done
	})
	return func() ([]string, error) {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(states), failed
	}
}

func (h *heldHead) resultState() (string, error) {
	body, err := h.s.process.tryCall(http.MethodGet, "/api/v1/issues/"+h.issue+"/results", "", http.StatusOK)
	if err != nil {
		return "", err
	}
	var answer struct {
		Checks []struct {
			CI *model.CheckCI `json:"ci"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return "", err
	}
	if len(answer.Checks) != 1 || answer.Checks[0].CI == nil {
		return "", fmt.Errorf("the results answer holds no CI of its one check: %s", body)
	}
	ci := answer.Checks[0].CI
	return fmt.Sprintf("%s %s: %s", ci.State, ci.Case, ci.Detail), nil
}
