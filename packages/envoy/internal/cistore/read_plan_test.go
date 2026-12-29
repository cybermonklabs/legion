package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
)

// planStart is the fake clock's time when a test of the read plan begins: every check run it
// records has its last event then.
var planStart = time.Date(2026, 11, 19, 16, 0, 0, 0, time.UTC)

func planAt(d time.Duration) int64 { return planStart.Add(d).UnixMilli() }

func planTime(d time.Duration) string { return planStart.Add(d).Format(time.RFC3339) }

type planRig struct {
	*heldRig
	conn *natsgo.Conn
	fake *clocktest.Fake
}

func newPlanRig(t *testing.T, options ...Option) *planRig {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	fake := clocktest.New(planStart)
	store := openStore(t, conn, append([]Option{WithClock(fake)}, options...)...)
	logs := &logtest.Buffer{}
	return &planRig{
		heldRig: &heldRig{t: t, store: store, z: testSummarizer(store, heldDebounce), pub: &recPub{}, logs: logs, logger: logging.NewWithWriter("test", logs)},
		conn:    conn,
		fake:    fake,
	}
}

// restart stands for the listener starting again: a store of its own on the same bucket, whose
// summary loop holds nothing in memory.
func (r *planRig) restart() {
	r.t.Helper()
	store := openStore(r.t, r.conn, WithClock(r.fake))
	r.store, r.z = store, testSummarizer(store, heldDebounce)
}

func actionsCheckRun(h head, name string, id uint64, suite, status, conclusion, observedAt string) contracts.CIObservation {
	run := h.check(name, id, status, conclusion, observedAt)
	run.AppID, run.SuiteID = contracts.GithubActionsAppID, suite
	return run
}

// runBody is the body of a workflow_run delivery of h's suite as GitHub sends it, its action the
// one GitHub sends with status. updatedAt is the run's updated_at, which for a completed attempt is
// its completion.
func runBody(t *testing.T, h head, suite string, attempt int, status, conclusion, startedAt, updatedAt string) map[string]any {
	t.Helper()
	suiteID, err := strconv.ParseFloat(suite, 64)
	if err != nil {
		t.Fatalf("suite id %q: %v", suite, err)
	}
	number, err := strconv.ParseFloat(h.number, 64)
	if err != nil {
		t.Fatalf("pull request number %q: %v", h.number, err)
	}
	run := map[string]any{
		"id": suiteID + 1_000_000, "check_suite_id": suiteID, "head_sha": h.sha, "path": ".github/workflows/ci.yaml",
		"event": "pull_request", "run_attempt": float64(attempt), "run_started_at": startedAt,
		"status": status, "conclusion": nil, "updated_at": updatedAt,
		"pull_requests": []any{map[string]any{"number": number}},
	}
	if conclusion != "" {
		run["conclusion"] = conclusion
	}
	return map[string]any{
		"action":       map[string]string{"queued": "requested", "in_progress": "in_progress", "completed": "completed"}[status],
		"repository":   map[string]any{"name": h.repo, "owner": map[string]any{"login": h.owner}},
		"workflow_run": run,
	}
}

// deliverRun folds a workflow_run delivery of h's suite (runBody) as the webhook route does.
func (r *planRig) deliverRun(h head, suite string, attempt int, status, conclusion, startedAt, updatedAt string) {
	r.t.Helper()
	r.deliver(h, runBody(r.t, h, suite, attempt, status, conclusion, startedAt, updatedAt))
}

// deliver folds a workflow_run delivery's body as the webhook route does: mapped by
// contracts.GithubSuiteEventObservations and written by RecordSuiteEvent. It then waits until the
// store's copy holds the record the bucket holds, so the pass after it reads what it wrote.
func (r *planRig) deliver(h head, body map[string]any) {
	r.t.Helper()
	observations := contracts.GithubSuiteEventObservations("workflow_run", body)
	if len(observations) != 1 {
		r.t.Fatalf("the workflow_run body maps to %+v, want one observation", observations)
	}
	if _, err := r.store.RecordSuiteEvent(context.Background(), observations[0]); err != nil {
		r.t.Fatalf("fold the workflow_run delivery %+v: %v", observations[0], err)
	}
	awaitRowAtStored(r.t, r.store, h)
}

// put records each observation as the webhook route does and waits until the store's copy holds
// the record the bucket holds, so the pass after it reads what it wrote.
func (r *planRig) put(observations ...contracts.CIObservation) {
	r.t.Helper()
	for _, observation := range observations {
		r.record(observation)
		awaitRowAtStored(r.t, r.store, head{observation.Owner, observation.Repo, observation.Number, observation.SHA})
	}
}

// heldField answers a field of the newest held line of h.
func (r *planRig) heldField(h head, field string) any {
	r.t.Helper()
	var value any
	for _, line := range r.heldLines() {
		if line["repo"] == h.repo && line["number"] == h.number {
			value = line[field]
		}
	}
	return value
}

// wantNoAsk runs the summary loop's pass at now and wants no read request of h in the bucket.
func (r *planRig) wantNoAsk(h head, now int64, what string) {
	r.t.Helper()
	r.pass(now)
	if entry, held := readRequestOf(r.t, r.store, h); held {
		r.t.Fatalf("%s (%s): a read request of %s at revision %d, want none:\n%s",
			what, time.UnixMilli(now).UTC().Format(time.RFC3339Nano), h.key(), entry.Revision(), r.logs.String())
	}
}

// wantAsk runs the summary loop's pass at now, wants a read request of h in the bucket, and then
// answers it as Dispatch does (DoneReading), so the next ask can be seen.
func answeredRead(read contracts.CIHead, entry jetstream.KeyValueEntry) contracts.CIReadRequest {
	return contracts.CIReadRequest{Head: read, Revision: entry.Revision(), Created: entry.Created()}
}

func (r *planRig) wantAsk(h head, now int64, what string) {
	r.t.Helper()
	r.pass(now)
	entry, held := readRequestOf(r.t, r.store, h)
	if !held {
		r.t.Fatalf("%s (%s): no read request of %s, want one:\n%s",
			what, time.UnixMilli(now).UTC().Format(time.RFC3339Nano), h.key(), r.logs.String())
	}
	writer := &Writer{store: r.store}
	if err := writer.DoneReading(context.Background(), answeredRead(contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, entry)); err != nil {
		r.t.Fatalf("%s: answer the read request: %v", what, err)
	}
}

// wantReasons wants the read lines the loop logged for h to name these reasons, in order.
func (r *planRig) wantReasons(h head, reasons ...string) {
	r.t.Helper()
	var got []string
	for _, line := range warnings(r.logs, readLine) {
		if line["repo"] == h.repo && line["number"] == h.number {
			reason, _ := line["reason"].(string)
			got = append(got, reason)
		}
	}
	if strings.Join(got, ",") != strings.Join(reasons, ",") {
		r.t.Fatalf("the read lines of %s name the reasons %q, want %q:\n%s", h.key(), got, reasons, r.logs.String())
	}
}

func planHead(number string) head {
	return head{"example-org", "example-repo", number, "5e1d0000000000000000000000000000000000" + number}
}

// A check run whose end GitHub never sent, of a workflow run attempt whose end it did send, is read
// 2 minutes after the attempt's end, not 10 minutes after the record's last event; the asks after
// it double as before.
func TestALostJobEndIsReadTwoMinutesAfterItsRunEnded(t *testing.T) {
	t.Parallel()
	r := newPlanRig(t)
	h := planHead("71")
	r.put(actionsCheckRun(h, "ci", 9711, "900", "in_progress", "", planTime(0)))
	r.deliverRun(h, "900", 1, "in_progress", "", planTime(-time.Minute), planTime(0))
	r.wantNoAsk(h, planAt(4*time.Minute), "before the run ended")
	r.deliverRun(h, "900", 1, "completed", "success", planTime(-time.Minute), planTime(4*time.Minute))
	r.wantNoAsk(h, planAt(6*time.Minute)-1, "a millisecond before 2 minutes after the run's end")
	r.wantAsk(h, planAt(6*time.Minute), "2 minutes after the run's end, 4 minutes before the held line")
	r.wantNoAsk(h, planAt(26*time.Minute)-1, "a millisecond before the second ask")
	r.wantAsk(h, planAt(26*time.Minute), "20 minutes after the first ask")
	r.wantReasons(h, "run_ended", "run_ended")
	if reason, at := r.heldField(h, "read_reason"), r.heldField(h, "read_at"); reason != "run_ended" || at != planTime(6*time.Minute) {
		t.Fatalf("the held line names the read plan %v at %v, want run_ended at %s:\n%s", reason, at, planTime(6*time.Minute), r.logs.String())
	}
}

// A check run of an attempt GitHub sent no end of at all is read 2 hours after the attempt started,
// not at the held line; the asks after it double as before.
func TestAnAttemptThatSendsNoEndIsReadTwoHoursAfterItStarted(t *testing.T) {
	t.Parallel()
	r := newPlanRig(t)
	h := planHead("72")
	r.put(actionsCheckRun(h, "ci", 9721, "900", "in_progress", "", planTime(0)))
	r.deliverRun(h, "900", 1, "in_progress", "", planTime(-time.Minute), planTime(0))
	r.wantNoAsk(h, planAt(heldAfter), "at the held line")
	r.wantHeldLines(1, "at the held line")
	r.wantNoAsk(h, planAt(119*time.Minute)-1, "a millisecond before 2 hours after the attempt started")
	r.wantAsk(h, planAt(119*time.Minute), "2 hours after the attempt started")
	r.wantNoAsk(h, planAt(139*time.Minute)-1, "a millisecond before the second ask")
	r.wantAsk(h, planAt(139*time.Minute), "20 minutes after the first ask")
	r.wantReasons(h, "backstop", "backstop")
	if reason, at := r.heldField(h, "read_reason"), r.heldField(h, "read_at"); reason != "backstop" || at != planTime(119*time.Minute) {
		t.Fatalf("the held line names the read plan %v at %v, want backstop at %s:\n%s", reason, at, planTime(119*time.Minute), r.logs.String())
	}
}

// A check run whose in_progress delivery was lost stays queued in the record; it belongs to an
// attempt the record knows, so the record waits for its end and asks no read, and its end settles
// the wait.
func TestACheckWhoseStartWasLostWaitsForItsEndWithNoRead(t *testing.T) {
	t.Parallel()
	r := newPlanRig(t)
	h := planHead("73")
	r.put(actionsCheckRun(h, "ci", 9731, "900", "queued", "", planTime(0)))
	r.deliverRun(h, "900", 1, "queued", "", planTime(-time.Minute), planTime(-time.Minute))
	r.deliverRun(h, "900", 1, "in_progress", "", planTime(-time.Minute), planTime(0))
	r.wantNoAsk(h, planAt(heldAfter), "at the held line")
	r.wantNoAsk(h, planAt(40*time.Minute), "40 minutes into the job")
	if running, _ := r.heldField(h, "running").([]any); len(running) != 1 || running[0] != "ci:queued" {
		t.Fatalf("the held line names the open checks %v, want the queued ci alone:\n%s", running, r.logs.String())
	}
	r.fake.Advance(45 * time.Minute)
	r.put(actionsCheckRun(h, "ci", 9731, "900", "completed", "success", planTime(45*time.Minute)))
	r.deliverRun(h, "900", 1, "completed", "success", planTime(-time.Minute), planTime(46*time.Minute))
	r.put(suiteObservation(h, "900", contracts.GithubActionsAppID, "completed", "success", planTime(46*time.Minute)))
	r.wantNoAsk(h, planAt(48*time.Minute), "2 minutes after the run's end")
	r.wantNoAsk(h, planAt(3*time.Hour), "past the attempt's 2 hours")
	r.wantReasons(h)
}

// A record that holds no facts of its check's suite, since GitHub's requested and in_progress
// workflow_run deliveries were lost, keeps today's schedule; the run's completed delivery alone,
// which names the attempt and its start, then asks a read 2 minutes after the run's end rather
// than at the next doubling.
func TestARecordWithNoSuiteFactsKeepsTodaysScheduleUntilItsRunEnds(t *testing.T) {
	t.Parallel()
	r := newPlanRig(t)
	h := planHead("74")
	r.put(actionsCheckRun(h, "ci", 9741, "900", "in_progress", "", planTime(0)))
	r.wantNoAsk(h, planAt(heldAfter)-1, "a millisecond before the held line")
	r.wantAsk(h, planAt(heldAfter), "at the held line")
	r.wantNoAsk(h, planAt(30*time.Minute)-1, "a millisecond before the second ask")
	r.wantAsk(h, planAt(30*time.Minute), "20 minutes after the first ask")
	r.deliverRun(h, "900", 1, "completed", "success", planTime(-time.Minute), planTime(45*time.Minute))
	r.wantNoAsk(h, planAt(47*time.Minute)-1, "a millisecond before 2 minutes after the run's end")
	r.wantAsk(h, planAt(47*time.Minute), "2 minutes after the run's end, 23 minutes before the third doubling ask")
	r.wantReasons(h, "held", "held", "run_ended")
}

// A re-run's check runs wait for their own attempt: the completion of attempt 1 says nothing of a
// check of attempt 2, which is read 2 hours after attempt 2 started.
func TestARerunsChecksWaitForTheirOwnAttempt(t *testing.T) {
	t.Parallel()
	r := newPlanRig(t)
	h := planHead("75")
	r.put(actionsCheckRun(h, "ci", 9751, "900", "in_progress", "", planTime(0)))
	r.deliverRun(h, "900", 1, "in_progress", "", planTime(-time.Minute), planTime(0))
	r.put(actionsCheckRun(h, "ci", 9751, "900", "completed", "failure", planTime(time.Second)))
	r.deliverRun(h, "900", 1, "completed", "failure", planTime(-time.Minute), planTime(time.Second))
	r.fake.Advance(20 * time.Minute)
	r.deliverRun(h, "900", 2, "queued", "", planTime(20*time.Minute), planTime(20*time.Minute))
	r.put(actionsCheckRun(h, "ci", 9752, "900", "queued", "", planTime(20*time.Minute)))
	r.wantNoAsk(h, planAt(21*time.Minute), "attempt 1 ended 20 minutes ago, attempt 2 just started")
	r.wantNoAsk(h, planAt(30*time.Minute), "at attempt 2's held line")
	r.wantNoAsk(h, planAt(140*time.Minute)-1, "a millisecond before 2 hours after attempt 2 started")
	r.wantAsk(h, planAt(140*time.Minute), "2 hours after attempt 2 started")
	r.wantReasons(h, "backstop")
}

// A workflow run GitHub cancelled is a run end like any other: a check run it left open, whose
// cancelled end GitHub never sent, is read 2 minutes after the run's end.
func TestACancelledRunIsARunEndLikeAnyOther(t *testing.T) {
	t.Parallel()
	r := newPlanRig(t)
	h := planHead("76")
	r.put(actionsCheckRun(h, "ci", 9761, "900", "in_progress", "", planTime(0)))
	r.put(actionsCheckRun(h, "lint", 9762, "900", "queued", "", planTime(0)))
	r.deliverRun(h, "900", 1, "in_progress", "", planTime(-time.Minute), planTime(0))
	r.deliverRun(h, "900", 1, "completed", "cancelled", planTime(-time.Minute), planTime(3*time.Minute))
	r.wantNoAsk(h, planAt(5*time.Minute)-1, "a millisecond before 2 minutes after the cancel")
	r.wantAsk(h, planAt(5*time.Minute), "2 minutes after the cancel")
	r.wantReasons(h, "run_ended")
}

// A head with several workflows asks first at the earliest time any of its open items is due, and
// then at each later due: every item covered, each attempt's backstop, and one ask where two attempts
// started together; one attempt ended, 2 minutes after its end; one item of another App, which no
// workflow_run names, puts the record on today's schedule.
func TestAHeadWithSeveralWorkflowsAsksAtEachDueEarliestFirst(t *testing.T) {
	t.Parallel()
	t.Run("every item covered: each attempt's backstop", func(t *testing.T) {
		t.Parallel()
		r := newPlanRig(t)
		h := planHead("77")
		r.put(actionsCheckRun(h, "ci", 9771, "900", "in_progress", "", planTime(0)))
		r.put(actionsCheckRun(h, "lint", 9772, "901", "in_progress", "", planTime(0)))
		r.deliverRun(h, "900", 1, "in_progress", "", planTime(-time.Minute), planTime(0))
		r.deliverRun(h, "901", 1, "in_progress", "", planTime(-20*time.Minute), planTime(0))
		r.wantNoAsk(h, planAt(heldAfter), "at the held line")
		r.wantNoAsk(h, planAt(100*time.Minute)-1, "a millisecond before the earlier attempt's 2 hours")
		r.wantAsk(h, planAt(100*time.Minute), "2 hours after the earlier attempt started")
		r.wantNoAsk(h, planAt(119*time.Minute)-1, "a millisecond before the later attempt's 2 hours")
		r.wantAsk(h, planAt(119*time.Minute), "2 hours after the later attempt started, a minute before the doubling ask")
		r.wantNoAsk(h, planAt(139*time.Minute)-1, "a millisecond before 20 minutes after the later backstop")
		r.wantAsk(h, planAt(139*time.Minute), "20 minutes after the later backstop")
		r.wantReasons(h, "backstop", "backstop", "backstop")
	})
	t.Run("two attempts that started together: one backstop", func(t *testing.T) {
		t.Parallel()
		r := newPlanRig(t)
		h := planHead("35")
		r.put(actionsCheckRun(h, "ci", 9351, "900", "in_progress", "", planTime(0)))
		r.put(actionsCheckRun(h, "lint", 9352, "901", "in_progress", "", planTime(0)))
		r.deliverRun(h, "900", 1, "in_progress", "", planTime(-time.Minute), planTime(0))
		r.deliverRun(h, "901", 1, "in_progress", "", planTime(-time.Minute), planTime(0))
		r.wantNoAsk(h, planAt(119*time.Minute)-1, "a millisecond before the attempts' 2 hours")
		r.wantAsk(h, planAt(119*time.Minute), "2 hours after both attempts started")
		r.wantNoAsk(h, planAt(139*time.Minute)-1, "a millisecond before 20 minutes after the backstop")
		r.wantAsk(h, planAt(139*time.Minute), "20 minutes after the backstop")
		r.wantReasons(h, "backstop", "backstop")
	})
	t.Run("one attempt ended: 2 minutes after its end", func(t *testing.T) {
		t.Parallel()
		r := newPlanRig(t)
		h := planHead("78")
		r.put(actionsCheckRun(h, "ci", 9781, "900", "in_progress", "", planTime(0)))
		r.put(actionsCheckRun(h, "lint", 9782, "901", "in_progress", "", planTime(0)))
		r.deliverRun(h, "900", 1, "completed", "success", planTime(-time.Minute), planTime(3*time.Minute))
		r.deliverRun(h, "901", 1, "in_progress", "", planTime(-time.Minute), planTime(0))
		r.wantNoAsk(h, planAt(5*time.Minute)-1, "a millisecond before 2 minutes after the ended attempt's end")
		r.wantAsk(h, planAt(5*time.Minute), "2 minutes after the ended attempt's end")
		r.wantReasons(h, "run_ended")
	})
	t.Run("an item of another App: today's schedule", func(t *testing.T) {
		t.Parallel()
		r := newPlanRig(t)
		h := planHead("79")
		r.put(actionsCheckRun(h, "ci", 9791, "900", "in_progress", "", planTime(0)))
		other := h.check("codeql", 9792, "in_progress", "", planTime(0))
		other.AppID, other.SuiteID = "57789", "300"
		r.put(other)
		r.deliverRun(h, "900", 1, "in_progress", "", planTime(-time.Minute), planTime(0))
		r.wantNoAsk(h, planAt(heldAfter)-1, "a millisecond before the held line")
		r.wantAsk(h, planAt(heldAfter), "at the held line")
		r.wantReasons(h, "held")
	})
}

// The rule reads the record, never the store of runs: a head of a repository whose runs the store
// does not hold (a private one) waits on the facts its own workflow_run deliveries wrote, and a
// head of a repository that sends no workflow_run delivery keeps today's schedule.
func TestARepositoryWhoseRunsTheStoreDoesNotHoldWaitsOnTheRecordsOwnFacts(t *testing.T) {
	t.Parallel()
	r := newPlanRig(t)
	private := head{"example-org", "private-repo", "80", "5e1d000000000000000000000000000000000080"}
	plain := head{"example-org", "no-actions-repo", "81", "5e1d000000000000000000000000000000000081"}
	r.put(actionsCheckRun(private, "ci", 9801, "900", "in_progress", "", planTime(0)))
	r.deliverRun(private, "900", 1, "in_progress", "", planTime(-time.Minute), planTime(0))
	other := plain.check("build", 9811, "in_progress", "", planTime(0))
	other.AppID, other.SuiteID = "57789", "300"
	r.put(other)
	r.pass(planAt(heldAfter))
	if entry, held := readRequestOf(t, r.store, private); held {
		t.Fatalf("at the held line: a read request of the private head at revision %d, want none before its attempt's 2 hours:\n%s", entry.Revision(), r.logs.String())
	}
	if _, held := readRequestOf(t, r.store, plain); !held {
		t.Fatalf("at the held line: no read request of the head with no workflow_run, want today's ask:\n%s", r.logs.String())
	}
	r.wantAsk(private, planAt(119*time.Minute), "2 hours after the private head's attempt started")
	r.wantReasons(private, "backstop")
	// Today's schedule asks the plain head again at its doubled wait, which the pass at 119
	// minutes finds past.
	r.wantReasons(plain, "held", "held")
}

// Dispatch keeps no state of its own for the rule: the request the listener wrote at the backstop
// is in the bucket for a Dispatch process that starts after it, and the listener asks again only
// at its doubled wait.
func TestADispatchThatStartsAgainFindsTheBackstopRequestInTheBucket(t *testing.T) {
	t.Parallel()
	r := newPlanRig(t)
	h := planHead("82")
	r.put(actionsCheckRun(h, "ci", 9821, "900", "in_progress", "", planTime(0)))
	r.deliverRun(h, "900", 1, "in_progress", "", planTime(-time.Minute), planTime(0))
	r.wantNoAsk(h, planAt(heldAfter), "at the held line")
	r.pass(planAt(119 * time.Minute))
	conn, cleanup := connectNATS(t)
	defer cleanup()
	restarted := dispatchWriter(t, conn)
	requests, err := restarted.ReadRequests(context.Background())
	if err != nil {
		t.Fatalf("the restarted Dispatch's listing of the read requests: %v", err)
	}
	if len(requests) != 1 || requests[0].Head != (contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}) {
		t.Fatalf("the restarted Dispatch lists the read requests %+v, want the one of %s", requests, h.key())
	}
	if err := restarted.DoneReading(context.Background(), requests[0]); err != nil {
		t.Fatalf("the restarted Dispatch's answer: %v", err)
	}
	r.wantNoAsk(h, planAt(139*time.Minute)-1, "a millisecond before the second ask")
	r.wantAsk(h, planAt(139*time.Minute), "20 minutes after the first ask")
	r.wantReasons(h, "backstop", "backstop")
}

// A listener that starts again holds no asks in memory: a record whose open items it cannot place
// in a known attempt asks at once, as before, but a covered record asks no sooner than its own
// facts say, so the restart makes no burst of reads.
func TestAListenerThatStartsAgainAsksNoCoveredRecordAtOnce(t *testing.T) {
	t.Parallel()
	r := newPlanRig(t)
	covered, uncovered := planHead("83"), planHead("84")
	r.put(actionsCheckRun(covered, "ci", 9831, "900", "in_progress", "", planTime(0)))
	r.deliverRun(covered, "900", 1, "in_progress", "", planTime(-time.Minute), planTime(0))
	r.put(actionsCheckRun(uncovered, "ci", 9841, "901", "in_progress", "", planTime(0)))
	r.wantNoAsk(covered, planAt(5*time.Minute), "before the held line")
	r.restart()
	r.pass(planAt(30 * time.Minute))
	if entry, held := readRequestOf(t, r.store, covered); held {
		t.Fatalf("the restarted listener asked a read of the covered record at once, at revision %d:\n%s", entry.Revision(), r.logs.String())
	}
	if _, held := readRequestOf(t, r.store, uncovered); !held {
		t.Fatalf("the restarted listener asked no read of the record with no suite facts, want one at once:\n%s", r.logs.String())
	}
	r.wantNoAsk(covered, planAt(119*time.Minute)-1, "a millisecond before 2 hours after the attempt started")
	r.wantAsk(covered, planAt(119*time.Minute), "2 hours after the attempt started")
	r.wantReasons(covered, "backstop")
	// Today's schedule asks the uncovered record again at its doubled wait, 20 minutes after the
	// restart's ask, which the pass at 119 minutes finds past.
	r.wantReasons(uncovered, "held", "held")
}

// A workflow_run delivery that completes an attempt writes the attempt's completion into the
// record, its updated_at, and keeps the first one written; an attempt still running and a run
// waiting for a person's approval, which GitHub reports completed with the conclusion
// action_required, write none. Dispatch's read of a workflow run, folded onto the commit's records
// (RecordSuiteEventHeld), writes it the same way.
func TestAWorkflowRunWritesItsAttemptsCompletionIntoTheRecord(t *testing.T) {
	t.Parallel()
	r := newPlanRig(t)
	h := planHead("85")
	attempts := func(suite string) string {
		t.Helper()
		entry, err := r.store.watcher.KV().WatchHandle().Get(t.Context(), h.key())
		if err != nil {
			t.Fatalf("read the record: %v", err)
		}
		var raw struct {
			SuiteFacts map[string]struct {
				Attempts json.RawMessage `json:"attempts"`
			} `json:"suite_facts"`
		}
		if err := json.Unmarshal(entry.Value(), &raw); err != nil {
			t.Fatalf("decode the record: %v", err)
		}
		return string(raw.SuiteFacts[suite].Attempts)
	}
	want := func(what, suite, wantAttempts string) {
		t.Helper()
		if got := attempts(suite); got != wantAttempts {
			t.Fatalf("%s: the record's attempts of suite %s are %s, want %s", what, suite, got, wantAttempts)
		}
	}
	r.put(actionsCheckRun(h, "ci", 9851, "900", "in_progress", "", planTime(0)))
	r.deliverRun(h, "900", 1, "in_progress", "", planTime(-time.Minute), planTime(0))
	want("in progress", "900", `[{"number":1,"started_at":"2026-11-19T15:59:00Z"}]`)
	r.deliverRun(h, "900", 1, "completed", "success", planTime(-time.Minute), planTime(4*time.Minute))
	completed := `[{"number":1,"started_at":"2026-11-19T15:59:00Z","completed_at":"2026-11-19T16:04:00Z"}]`
	want("completed", "900", completed)
	r.deliverRun(h, "900", 1, "completed", "success", planTime(-time.Minute), planTime(9*time.Minute))
	want("completed again with a later updated_at", "900", completed)
	r.deliverRun(h, "901", 1, "completed", "action_required", planTime(-time.Minute), planTime(time.Minute))
	want("waiting for approval", "901", `[{"number":1,"started_at":"2026-11-19T15:59:00Z"}]`)
	notCompleted := runBody(t, h, "903", 1, "completed", "success", planTime(-time.Minute), planTime(2*time.Minute))
	notCompleted["action"] = "in_progress"
	r.deliver(h, notCompleted)
	want("a delivery whose action is not completed", "903", `[{"number":1,"started_at":"2026-11-19T15:59:00Z"}]`)

	read, ok := contracts.GithubWorkflowRunObservation(h.owner, h.repo, map[string]any{
		"id": float64(1000902), "check_suite_id": float64(902), "head_sha": h.sha, "path": ".github/workflows/lint.yaml",
		"event": "pull_request", "run_attempt": float64(2), "run_started_at": planTime(10 * time.Minute),
		"status": "completed", "conclusion": "failure", "updated_at": planTime(12 * time.Minute),
	})
	if !ok {
		t.Fatal("Dispatch's read of the workflow run maps to no observation")
	}
	waitCached(t, r.store, h.key(), func(st State) bool { return len(st.SuiteFacts) == 3 })
	if _, err := r.store.RecordSuiteEventHeld(context.Background(), read); err != nil {
		t.Fatalf("fold Dispatch's read: %v", err)
	}
	want("Dispatch's read", "902", `[{"number":2,"started_at":"2026-11-19T16:10:00Z","completed_at":"2026-11-19T16:12:00Z"}]`)
}

// A covered record asks at its backstop even where that falls before the held line: an attempt that
// started 2 hours before the record's last event less a minute is read a minute after that event.
func TestABackstopBeforeTheHeldLineIsNotPutOffToIt(t *testing.T) {
	t.Parallel()
	r := newPlanRig(t)
	h := planHead("89")
	r.put(actionsCheckRun(h, "ci", 9891, "900", "in_progress", "", planTime(0)))
	r.deliverRun(h, "900", 1, "in_progress", "", planTime(-119*time.Minute), planTime(0))
	r.wantNoAsk(h, planAt(time.Minute)-1, "a millisecond before 2 hours after the attempt started")
	r.wantAsk(h, planAt(time.Minute), "2 hours after the attempt started, 9 minutes before the held line")
	r.wantReasons(h, "backstop")
}

// A covered record asks at its backstop while other checks of the head keep changing, which puts
// the held line off at each change, and those changes make it ask no more often than its doubling
// wait.
func TestABackstopIsNeitherPutOffNorRepeatedByOtherChecksChanging(t *testing.T) {
	t.Parallel()
	r := newPlanRig(t)
	h := planHead("90")
	r.put(actionsCheckRun(h, "ci", 9901, "900", "in_progress", "", planTime(0)))
	r.deliverRun(h, "900", 1, "in_progress", "", planTime(-time.Minute), planTime(0))
	for m := 5; m <= 150; m += 5 {
		r.fake.Advance(5 * time.Minute)
		r.put(actionsCheckRun(h, fmt.Sprintf("step-%d", m), uint64(9910+m), "900", "completed", "success", planTime(time.Duration(m)*time.Minute)))
		switch at := planAt(time.Duration(m) * time.Minute); m {
		case 115:
			r.wantNoAsk(h, at, "4 minutes before the backstop")
			r.wantAsk(h, planAt(119*time.Minute), "at the backstop, 4 minutes after another check changed")
		case 135:
			r.wantNoAsk(h, at, "a check changed 16 minutes after the first ask")
			r.wantAsk(h, planAt(139*time.Minute), "20 minutes after the first ask")
		default:
			r.wantNoAsk(h, at, fmt.Sprintf("another check changed at minute %d", m))
		}
	}
	r.wantReasons(h, "backstop", "backstop")
}

// A covered suite that holds the head with no open check run, whose check_suite completed delivery
// GitHub never sent, is read 2 minutes after its run ended.
func TestAHoldingSuiteAloneIsReadTwoMinutesAfterItsRunEnded(t *testing.T) {
	t.Parallel()
	r := newPlanRig(t)
	h := planHead("91")
	r.put(actionsCheckRun(h, "ci", 9911, "900", "completed", "success", planTime(0)))
	r.put(suiteObservation(h, "900", contracts.GithubActionsAppID, "in_progress", "", planTime(0)))
	r.deliverRun(h, "900", 1, "completed", "success", planTime(-time.Minute), planTime(3*time.Minute))
	r.wantNoAsk(h, planAt(5*time.Minute)-1, "a millisecond before 2 minutes after the run's end")
	r.wantAsk(h, planAt(5*time.Minute), "2 minutes after the run's end")
	r.wantReasons(h, "run_ended")
}

// A check run the record placed in an attempt (a workflow_job delivery's note) waits for that
// attempt alone: a newer attempt's completion says nothing of it.
func TestAPlacedCheckWaitsForItsOwnAttemptNotTheNewest(t *testing.T) {
	t.Parallel()
	r := newPlanRig(t)
	h := planHead("92")
	r.put(actionsCheckRun(h, "deploy", 9921, "900", "in_progress", "", planTime(0)))
	r.deliverRun(h, "900", 1, "completed", "failure", planTime(-60*time.Minute), planTime(-50*time.Minute))
	r.deliverRun(h, "900", 2, "in_progress", "", planTime(-40*time.Minute), planTime(-40*time.Minute))
	if _, err := r.store.NoteJobAttempt(context.Background(), contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 9921, Attempt: 2}); err != nil {
		t.Fatalf("note the job's attempt: %v", err)
	}
	awaitRowAtStored(t, r.store, h)
	r.deliverRun(h, "900", 3, "completed", "success", planTime(-20*time.Minute), planTime(time.Minute))
	r.wantNoAsk(h, planAt(3*time.Minute), "2 minutes after attempt 3 ended")
	r.wantNoAsk(h, planAt(heldAfter), "at the held line")
	r.wantNoAsk(h, planAt(80*time.Minute)-1, "a millisecond before 2 hours after attempt 2 started")
	r.wantAsk(h, planAt(80*time.Minute), "2 hours after attempt 2 started")
	r.wantReasons(h, "backstop")
}

// A check run that started after the only attempt the record knows completed belongs to a re-run
// whose workflow_run delivery has not come yet: it is not taken for a check of the ended attempt, so
// the record asks no read at once; the re-run's delivery then covers it.
func TestARerunsCheckThatComesBeforeItsAttemptIsNotTakenForTheEndedOne(t *testing.T) {
	t.Parallel()
	r := newPlanRig(t)
	h := planHead("93")
	rerun := actionsCheckRun(h, "ci", 9931, "900", "queued", "", planTime(0))
	rerun.StartedAt = planTime(0)
	r.put(rerun)
	r.deliverRun(h, "900", 1, "completed", "failure", planTime(-30*time.Minute), planTime(-10*time.Minute))
	r.wantNoAsk(h, planAt(time.Minute), "a minute after the re-run's check, before its attempt's delivery")
	r.deliverRun(h, "900", 2, "queued", "", planTime(-30*time.Second), planTime(-30*time.Second))
	r.wantNoAsk(h, planAt(heldAfter), "at the held line")
	r.wantNoAsk(h, planAt(2*time.Hour-30*time.Second)-1, "a millisecond before 2 hours after attempt 2 started")
	r.wantAsk(h, planAt(2*time.Hour-30*time.Second), "2 hours after attempt 2 started")
	r.wantReasons(h, "backstop")
}

// After a re-run of the failed jobs, a job of the first attempt whose end GitHub never sent started
// before the re-run did: it is not taken for a check of the re-run, so the record keeps today's
// schedule rather than waiting for the re-run's 2 hours.
func TestAnEarlierAttemptsOpenCheckIsNotTakenForTheRerunsCheck(t *testing.T) {
	t.Parallel()
	r := newPlanRig(t)
	h := planHead("94")
	stale := actionsCheckRun(h, "build", 9941, "900", "in_progress", "", planTime(-30*time.Minute))
	stale.StartedAt = planTime(-30 * time.Minute)
	r.put(stale)
	r.put(actionsCheckRun(h, "test", 9942, "900", "completed", "failure", planTime(-12*time.Minute)))
	r.deliverRun(h, "900", 1, "completed", "failure", planTime(-31*time.Minute), planTime(-10*time.Minute))
	r.deliverRun(h, "900", 2, "queued", "", planTime(0), planTime(0))
	rerun := actionsCheckRun(h, "test", 9943, "900", "queued", "", planTime(0))
	rerun.StartedAt = planTime(0)
	r.put(rerun)
	r.wantNoAsk(h, planAt(heldAfter)-1, "a millisecond before the held line")
	r.wantAsk(h, planAt(heldAfter), "at the held line, as today")
	r.wantReasons(h, "held")
}

// A later attempt's end is read 2 minutes after it even where an earlier attempt of the head is past
// its backstop and on its doubling wait. Each attempt's backstop is read, the later one a minute
// after the earlier, and the doubling runs from the later.
func TestALaterRunEndIsReadAfterAnEarlierBackstop(t *testing.T) {
	t.Parallel()
	r := newPlanRig(t)
	h := planHead("95")
	r.put(actionsCheckRun(h, "ci", 9951, "900", "in_progress", "", planTime(0)))
	r.put(actionsCheckRun(h, "lint", 9952, "901", "in_progress", "", planTime(0)))
	r.deliverRun(h, "900", 1, "in_progress", "", planTime(-time.Minute), planTime(0))
	r.deliverRun(h, "901", 1, "in_progress", "", planTime(0), planTime(0))
	r.wantNoAsk(h, planAt(heldAfter), "at the held line")
	r.wantAsk(h, planAt(119*time.Minute), "the earlier attempt's backstop")
	r.wantAsk(h, planAt(120*time.Minute), "the later attempt's backstop, a minute after the first")
	r.wantNoAsk(h, planAt(140*time.Minute)-1, "a millisecond before 20 minutes after the later backstop")
	r.wantAsk(h, planAt(140*time.Minute), "20 minutes after the later backstop")
	r.wantAsk(h, planAt(180*time.Minute), "40 minutes after the third ask")
	r.deliverRun(h, "901", 1, "completed", "success", planTime(0), planTime(185*time.Minute))
	r.wantNoAsk(h, planAt(187*time.Minute)-1, "a millisecond before 2 minutes after the later run's end")
	r.wantAsk(h, planAt(187*time.Minute), "2 minutes after the later run's end, 73 minutes before the doubling ask")
	r.wantNoAsk(h, planAt(207*time.Minute)-1, "a millisecond before 20 minutes after it")
	r.wantAsk(h, planAt(207*time.Minute), "20 minutes after the run-end ask")
	r.wantReasons(h, "backstop", "backstop", "backstop", "backstop", "run_ended", "run_ended")
}

// A run end that reaches the record late, past its 2 minutes, asks at once; the next ask waits the
// doubled wait from then.
func TestALateRunEndAsksAtOnce(t *testing.T) {
	t.Parallel()
	r := newPlanRig(t)
	h := planHead("97")
	r.put(actionsCheckRun(h, "ci", 9971, "900", "in_progress", "", planTime(0)))
	r.deliverRun(h, "900", 1, "in_progress", "", planTime(-time.Minute), planTime(0))
	r.wantNoAsk(h, planAt(heldAfter), "at the held line")
	r.deliverRun(h, "900", 1, "completed", "success", planTime(-time.Minute), planTime(5*time.Minute))
	r.wantAsk(h, planAt(30*time.Minute), "the late run end, 23 minutes past its 2 minutes")
	r.wantNoAsk(h, planAt(50*time.Minute)-1, "a millisecond before 20 minutes after it")
	r.wantAsk(h, planAt(50*time.Minute), "20 minutes after the late ask")
	r.wantReasons(h, "run_ended", "run_ended")
}

// A head whose check runs all finished but whose GitHub Actions suite's check_suite completed
// delivery never came holds for the missing suite with no check open. It is read 2 minutes after the
// suite's run ended where the record knows that end, and 2 hours after the run started, read from
// its check runs' starts, where it knows nothing of the run.
func TestALostSuiteEndIsReadOnTheRunsPlan(t *testing.T) {
	t.Parallel()
	r := newPlanRig(t)
	ended, unknown := planHead("98"), planHead("99")
	r.put(actionsCheckRun(ended, "ci", 9981, "900", "completed", "success", planTime(0)))
	r.deliverRun(ended, "900", 1, "completed", "success", planTime(-30*time.Minute), planTime(time.Minute))
	run := actionsCheckRun(unknown, "ci", 9991, "901", "completed", "success", planTime(0))
	run.StartedAt = planTime(-30 * time.Minute)
	r.put(run)
	r.wantNoAsk(ended, planAt(3*time.Minute)-1, "a millisecond before 2 minutes after the run's end")
	r.wantAsk(ended, planAt(3*time.Minute), "2 minutes after the run's end")
	r.wantNoAsk(unknown, planAt(heldAfter), "at the held line")
	r.wantNoAsk(unknown, planAt(90*time.Minute)-1, "a millisecond before 2 hours after its check started")
	r.wantAsk(unknown, planAt(90*time.Minute), "2 hours after its check started")
	r.wantReasons(unknown, "backstop")
}

// A head with two jobs in one GitHub Actions suite, whose job B's check_run deliveries GitHub never
// sent, holds once job A and the suite complete for a suite short of its runs: the suite counts 2
// and the record holds A alone. It is read once, 2 minutes after its workflow run ended as the
// workflow_run delivery names that end, though the suite's own completion came a minute later. The
// read writes B as Dispatch's whole read of the head does, the head is then ready, the listener asks
// Dispatch to verify its settlement, and Dispatch's mark of that read publishes the settlement at
// the pass that comes between the mark and Dispatch's delete of the verify request. A head the read
// leaves short, as one whose second run GitHub lists only later, is not read at that attempt's due
// again: it asks on the doubling wait (20, 40, 80 and 160 minutes after its asks), as a short re-run
// does on main, until 6 hours after its last event. An unrelated run that moves the last event
// restores the doubling wait. Without that event the asks stay stopped.
func TestAShortSuiteIsReadOnceAtItsRunsEndAndItsReadLetsTheHeadSettle(t *testing.T) {
	t.Parallel()
	r := newPlanRig(t, WithVerify(true))
	h, left, still := planHead("70"), planHead("69"), planHead("68")
	for _, x := range []head{h, left, still} {
		r.put(actionsCheckRun(x, "a", 9701, "900", "in_progress", "", planTime(0)))
		r.deliverRun(x, "900", 1, "in_progress", "", planTime(-time.Minute), planTime(0))
	}
	r.wantNoAsk(h, planAt(heldAfter), "while job A runs, at the held line")
	for _, x := range []head{h, left, still} {
		r.put(actionsCheckRun(x, "a", 9701, "900", "completed", "success", planTime(20*time.Minute)))
		r.deliverRun(x, "900", 1, "completed", "success", planTime(-time.Minute), planTime(20*time.Minute))
		r.put(completedSuite(x, "900", 2, planTime(21*time.Minute)))
	}
	r.wantNoAsk(h, planAt(22*time.Minute)-1, "a millisecond before 2 minutes after the run's end")
	r.wantAsk(h, planAt(22*time.Minute), "2 minutes after the run's end, a minute before 2 minutes after the suite's completion")
	r.wantAsk(left, planAt(22*time.Minute), "2 minutes after the run's end")
	r.wantAsk(still, planAt(22*time.Minute), "2 minutes after the run's end")
	writer := dispatchWriter(t, r.conn, WithWriterClock(stampsOn(t, r.fake)))
	read := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
	if _, err := writer.RecordHeadRuns(t.Context(), read, []contracts.CIObservation{
		actionsCheckRun(h, "a", 9701, "900", "completed", "success", planTime(20*time.Minute)),
		actionsCheckRun(h, "b", 9702, "900", "completed", "success", planTime(5*time.Minute)),
	}); err != nil {
		t.Fatalf("write the runs Dispatch's read of %s listed: %v", h.key(), err)
	}
	awaitRowAtStored(t, r.store, h)
	at := 23 * time.Minute
	var verify uint64
	for ; ; at += time.Minute {
		r.pass(planAt(at))
		if entry, err := r.store.kv().Get(verifyKey(h.owner, h.repo, h.number, h.sha)); err == nil {
			verify = entry.Revision()
			break
		}
		if at >= time.Hour {
			t.Fatalf("no verify request of %s by %v after the read wrote job B, want the listener to ask Dispatch to verify the settlement:\n%s", h.key(), at, r.logs.String())
		}
	}
	// The store stamps its claims on the fake clock, which the passes above did not move: it moves to
	// the next pass, so the claim the listener refreshes there is live when it publishes.
	r.fake.Advance(planStart.Add(at + time.Minute).Sub(r.fake.Now()))
	published := r.pub.count()
	if _, err := writer.MarkVerified(t.Context(), read, verify, streamOf(t, writer)); err != nil {
		t.Fatalf("mark %s verified at the request's revision %d: %v", h.key(), verify, err)
	}
	awaitRowAtStored(t, r.store, h)
	r.pass(planAt(at + time.Minute))
	if r.pub.count() == published {
		t.Fatalf("Dispatch's mark of its read of %s published no settlement, want the head's:\n%s", h.key(), r.logs.String())
	}
	var settled Summary
	if err := json.Unmarshal([]byte(r.pub.last().Payload), &settled); err != nil || settled.SHA != h.sha || settled.Passed.Count != 2 {
		t.Fatalf("the settlement published is %+v (%v), want %s's with jobs A and B passed", settled, err, h.key())
	}
	r.wantNoAsk(left, planAt(42*time.Minute)-1, "a millisecond before 20 minutes after the read that left the suite short")
	r.wantAsk(left, planAt(42*time.Minute), "20 minutes after the read that left the suite short")
	r.wantAsk(still, planAt(42*time.Minute), "20 minutes after the read that left the suite short")
	r.wantNoAsk(left, planAt(82*time.Minute)-1, "a millisecond before 40 minutes after that ask")
	r.wantAsk(left, planAt(82*time.Minute), "40 minutes after that ask")
	r.wantAsk(still, planAt(82*time.Minute), "40 minutes after that ask")
	r.wantAsk(left, planAt(162*time.Minute), "80 minutes after that ask")
	r.wantAsk(still, planAt(162*time.Minute), "80 minutes after that ask")
	r.wantAsk(left, planAt(322*time.Minute), "160 minutes after that ask")
	r.wantAsk(still, planAt(322*time.Minute), "160 minutes after that ask")
	r.wantNoAsk(left, planAt(10*time.Hour), "past 6 hours after the record's last event")
	r.fake.Advance(planStart.Add(10 * time.Hour).Sub(r.fake.Now()))
	r.put(codeQLRun(left, 9703, "300"))
	r.wantNoAsk(left, planAt(642*time.Minute)-1, "a millisecond before 320 minutes after the last ask, a later event having moved the end")
	r.wantAsk(left, planAt(642*time.Minute), "320 minutes after the last ask, within 6 hours after the later event")
	r.wantNoAsk(still, planAt(642*time.Minute), "320 minutes after the last ask, past 6 hours after the record's last event, which no later event moved")
	r.wantReasons(h, "suite_short")
	r.wantReasons(left, "suite_short", "suite_short", "suite_short", "suite_short", "suite_short", "suite_short")
	r.wantReasons(still, "suite_short", "suite_short", "suite_short", "suite_short", "suite_short")
}

// A listener that starts again past a covered record's due, while the request asked at that due
// still waits, leaves that request as it is: it was written at the due, so Dispatch's read of it
// starts after the due. The restarted listener's asks go on from its own first ask.
func TestAListenerThatStartsAgainPastADueKeepsARequestAskedAtIt(t *testing.T) {
	t.Parallel()
	r := newPlanRig(t)
	h := planHead("96")
	r.put(actionsCheckRun(h, "ci", 9961, "900", "in_progress", "", planTime(0)))
	r.deliverRun(h, "900", 1, "in_progress", "", planTime(-time.Minute), planTime(0))
	r.wantNoAsk(h, planAt(heldAfter), "at the held line")
	r.pass(planAt(119 * time.Minute))
	asked, held := readRequestOf(t, r.store, h)
	if !held {
		t.Fatalf("no read request of %s at the backstop:\n%s", h.key(), r.logs.String())
	}
	r.restart()
	r.pass(planAt(125 * time.Minute))
	if still, held := readRequestOf(t, r.store, h); !held || still.Revision() != asked.Revision() {
		t.Fatalf("the restarted listener left the request asked at the backstop as %v, want it at revision %d:\n%s", still, asked.Revision(), r.logs.String())
	}
	if err := (&Writer{store: r.store}).DoneReading(t.Context(), answeredRead(contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, asked)); err != nil {
		t.Fatalf("answer the read request: %v", err)
	}
	r.wantNoAsk(h, planAt(145*time.Minute)-1, "a millisecond before 20 minutes after the restarted listener's first ask")
	r.wantAsk(h, planAt(145*time.Minute), "20 minutes after the restarted listener's first ask")
	r.wantReasons(h, "backstop", "backstop", "backstop")
}

// A listener that starts again past a due of a covered record's plan, where no request asked at or
// after that due waits in the bucket, asks at once: no read that began after the due is known.
func TestAListenerThatStartsAgainPastADueNoRequestFollowedAsksAtOnce(t *testing.T) {
	t.Parallel()
	r := newPlanRig(t)
	h := planHead("68")
	r.put(actionsCheckRun(h, "ci", 9681, "900", "in_progress", "", planTime(0)))
	r.deliverRun(h, "900", 1, "in_progress", "", planTime(-time.Minute), planTime(0))
	r.wantNoAsk(h, planAt(5*time.Minute), "while the job runs")
	r.deliverRun(h, "900", 1, "completed", "success", planTime(-time.Minute), planTime(10*time.Minute))
	r.restart()
	r.wantAsk(h, planAt(13*time.Minute), "the restarted listener, a minute past the run end's due that no listener asked")
	r.wantNoAsk(h, planAt(33*time.Minute)-1, "a millisecond before 20 minutes after that ask")
	r.wantAsk(h, planAt(33*time.Minute), "20 minutes after the restart's ask")
	r.wantReasons(h, "run_ended", "run_ended")
}

// A short suite and a missing one whose runs ended at the same time each keep their due: a read at
// that time that leaves both gaps, as one GitHub's listings lag behind would, leaves the missing
// suite its asks after it, while the short one is not asked at its due again. Each ask is counted
// by the missing suite's rule (run_ended), whose asks go on after it. The control is the missing
// suite's run ending a second later, so that the plan's two dues are apart.
func TestAShortAndAMissingSuiteDueAtOneTimeKeepTheMissingOnesAsks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		h    head
		lag  time.Duration
	}{
		{"at one time", planHead("60"), 0},
		{"a second apart", planHead("61"), time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newPlanRig(t)
			h := row.h
			r.put(actionsCheckRun(h, "a", 9601, "900", "completed", "success", planTime(20*time.Minute)))
			r.deliverRun(h, "900", 1, "completed", "success", planTime(-time.Minute), planTime(20*time.Minute))
			r.put(completedSuite(h, "900", 2, planTime(20*time.Minute)))
			r.put(actionsCheckRun(h, "c", 9603, "901", "completed", "success", planTime(20*time.Minute)))
			r.deliverRun(h, "901", 1, "completed", "success", planTime(-time.Minute), planTime(20*time.Minute+row.lag))
			due := 22*time.Minute + row.lag
			r.wantAsk(h, planAt(due), "2 minutes after the later run's end")
			r.wantNoAsk(h, planAt(due+20*time.Minute)-1, "a millisecond before 20 minutes after that ask")
			r.wantAsk(h, planAt(due+20*time.Minute), "20 minutes after that ask, for the missing suite")
			r.wantReasons(h, "run_ended", "run_ended")
		})
	}
}

// A due is served only by a read that starts at or after it. A request the listener asked at the
// held line, still waiting when a run end's due comes, may be one Dispatch is reading from before
// the due: the ask at the due writes the request again, so Dispatch's answer of the old one
// (DoneReading at its revision) leaves the new one, which Dispatch's next listing reads after the
// due. The control is the old request answered before the due: the ask at the due writes a new one.
func TestARequestAskedBeforeADueIsAskedAgainAtTheDue(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		h              head
		answeredBefore bool
	}{
		{"answered after the due", planHead("62"), false},
		{"answered before the due", planHead("66"), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newPlanRig(t)
			h := row.h
			read := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
			writer := &Writer{store: r.store}
			r.put(actionsCheckRun(h, "ci", 9621, "900", "in_progress", "", planTime(0)))
			r.pass(planAt(heldAfter))
			old, held := readRequestOf(t, r.store, h)
			if !held {
				t.Fatalf("no read request of %s at the held line:\n%s", h.key(), r.logs.String())
			}
			r.deliverRun(h, "900", 1, "completed", "success", planTime(-time.Minute), planTime(20*time.Minute))
			if row.answeredBefore {
				if err := writer.DoneReading(t.Context(), answeredRead(read, old)); err != nil {
					t.Fatalf("answer the held line's request: %v", err)
				}
			}
			r.pass(planAt(22 * time.Minute))
			asked, held := readRequestOf(t, r.store, h)
			if !held || asked.Revision() == old.Revision() {
				t.Fatalf("at the run end's due the read request of %s is %v, want one written after the held line's at revision %d:\n%s", h.key(), asked, old.Revision(), r.logs.String())
			}
			if err := writer.DoneReading(t.Context(), answeredRead(read, old)); err != nil {
				t.Fatalf("answer the held line's request: %v", err)
			}
			if still, held := readRequestOf(t, r.store, h); !held || still.Revision() != asked.Revision() {
				t.Fatalf("Dispatch's answer of the held line's request left %v, want the request asked at the due at revision %d", still, asked.Revision())
			}
		})
	}
}

// A listener that starts again past a due asks at once though Dispatch answered an older request
// after the due while no listener ran: that read may have begun before the due. The control is that
// request answered before the due. The answer's delete marker and the due are on one clock: the NATS
// server stamps the marker (answeredAt), and the run's end is placed from that stamp, so that the
// marker falls after the due in the first row and before it in the control. A listener that took a
// marker after a due for a read that served it would ask in the control alone.
func TestAListenerThatStartsAgainPastADueAsksThoughAnOlderRequestWasAnsweredAfterIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		h              head
		answeredBefore bool
	}{
		{"answered after the due", planHead("63"), false},
		{"answered before the due", planHead("67"), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newPlanRig(t)
			h := row.h
			read := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
			r.put(actionsCheckRun(h, "ci", 9631, "900", "in_progress", "", planTime(0)))
			r.pass(planAt(heldAfter))
			old, held := readRequestOf(t, r.store, h)
			if !held {
				t.Fatalf("no read request of %s at the held line:\n%s", h.key(), r.logs.String())
			}
			if err := (&Writer{store: r.store}).DoneReading(t.Context(), answeredRead(read, old)); err != nil {
				t.Fatalf("answer the held line's request: %v", err)
			}
			answered := answeredAt(t, r.store, h)
			end := answered.Truncate(time.Second).Add(-3 * time.Minute)
			if row.answeredBefore {
				end = answered.Truncate(time.Second).Add(time.Second - time.Minute)
			}
			due := end.Add(readGrace)
			if answered.Before(due) != row.answeredBefore {
				t.Fatalf("Dispatch answered at %s and the run end's due is %s, want the answer before the due %t",
					answered.Format(time.RFC3339Nano), due.Format(time.RFC3339), row.answeredBefore)
			}
			r.restart()
			r.deliverRun(h, "900", 1, "completed", "success", planTime(-time.Minute), end.Format(time.RFC3339))
			at := due
			if answered.After(at) {
				at = answered
			}
			r.wantAsk(h, at.Add(time.Minute).UnixMilli(), "the restarted listener, a minute past both the run end's due and Dispatch's answer")
			r.wantReasons(h, "held", "run_ended")
		})
	}
}

// answeredAt answers when the NATS server stored the delete marker that Dispatch's answer of h's read
// request left (DoneReading), on the server's own clock.
func answeredAt(t *testing.T, s *Store, h head) time.Time {
	t.Helper()
	entry, err := s.kv().NewestFromLeader(t.Context(), readKey(h.owner, h.repo, h.number, h.sha))
	if err != nil || entry.Operation() == natsgo.KeyValuePut {
		t.Fatalf("the newest entry of the read request of %s is %v (%v), want Dispatch's delete marker", h.key(), entry, err)
	}
	return entry.Created()
}

// A listener that starts again past two dues of a plan, while the request asked at the first still
// waits, writes it again: that request serves the first due alone, and a read must begin after the
// second.
func TestAListenerThatStartsAgainPastASecondDueAsksAgainOverTheFirstDuesRequest(t *testing.T) {
	t.Parallel()
	r := newPlanRig(t)
	h := planHead("64")
	r.put(actionsCheckRun(h, "ci", 9641, "900", "in_progress", "", planTime(0)))
	r.put(actionsCheckRun(h, "lint", 9642, "901", "in_progress", "", planTime(0)))
	r.deliverRun(h, "900", 1, "completed", "success", planTime(-time.Minute), planTime(20*time.Minute))
	r.deliverRun(h, "901", 1, "in_progress", "", planTime(0), planTime(0))
	r.pass(planAt(22 * time.Minute))
	first, held := readRequestOf(t, r.store, h)
	if !held {
		t.Fatalf("no read request of %s at the first run end's due:\n%s", h.key(), r.logs.String())
	}
	r.restart()
	r.deliverRun(h, "901", 1, "completed", "success", planTime(0), planTime(30*time.Minute))
	r.pass(planAt(34 * time.Minute))
	if again, held := readRequestOf(t, r.store, h); !held || again.Revision() == first.Revision() {
		t.Fatalf("past the second run end's due the read request of %s is %v, want one written after the first due's at revision %d:\n%s", h.key(), again, first.Revision(), r.logs.String())
	}
}

// A short suite's attempt is read once at its due, whatever moves its due. The suite's completion
// reached the record before its workflow run's, so its due comes 2 minutes after the suite's
// completion; the workflow run's completion, which names an end a minute later, moves the due past
// that ask, and the attempt is not read again at the moved due: the next ask waits for the doubling
// wait, 20 minutes after the one ask. The control is the run's completion coming before the first
// ask: the one ask comes at the moved due.
func TestAShortSuitesAttemptIsReadOnceThoughItsRunsCompletionMovesItsDue(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		h         head
		runBefore bool
	}{
		{"the run's completion after the ask", planHead("65"), false},
		{"the run's completion before the ask", planHead("80"), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newPlanRig(t)
			h := row.h
			r.put(actionsCheckRun(h, "a", 9651, "900", "in_progress", "", planTime(0)))
			r.deliverRun(h, "900", 1, "in_progress", "", planTime(-time.Minute), planTime(0))
			r.put(actionsCheckRun(h, "a", 9651, "900", "completed", "success", planTime(19*time.Minute)))
			r.put(completedSuite(h, "900", 2, planTime(20*time.Minute)))
			complete := func() {
				r.deliverRun(h, "900", 1, "completed", "success", planTime(-time.Minute), planTime(21*time.Minute))
			}
			if row.runBefore {
				complete()
				r.wantNoAsk(h, planAt(23*time.Minute)-1, "a millisecond before 2 minutes after the run's end")
				r.wantAsk(h, planAt(23*time.Minute), "2 minutes after the run's end")
			} else {
				r.wantNoAsk(h, planAt(22*time.Minute)-1, "a millisecond before 2 minutes after the suite's completion")
				r.wantAsk(h, planAt(22*time.Minute), "2 minutes after the suite's completion")
				complete()
			}
			r.wantNoAsk(h, planAt(23*time.Minute), "2 minutes after the run's end")
			r.wantNoAsk(h, planAt(40*time.Minute), "before the doubling wait's ask, 20 minutes after the one ask")
			r.wantReasons(h, "suite_short")
		})
	}
}

// A write of the request asked at a due that NATS refuses serves no due: a minute later the listener
// asks again, and writes its request over the older one that still waits. The older request is the
// one asked at the held line, before the short suite's due, so the ask at the due must write the
// request again, and NATS refuses that update. The retry's request survives Dispatch's answer of the
// older one (DoneReading at its revision), and it is the attempt's one read at its due: no ask
// follows it before the doubling wait's, 20 minutes after the retry.
func TestARefusedWriteAtADueIsTriedAgainOverTheOlderRequest(t *testing.T) {
	t.Parallel()
	r := newPlanRig(t)
	kv := &writeKV{KeyValue: r.store.watcher.KV().Legacy(), written: map[string][]writtenState{}}
	useKV(t, r.store, kv)
	h := planHead("30")
	read := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
	writer := &Writer{store: r.store}
	r.put(actionsCheckRun(h, "a", 9301, "900", "in_progress", "", planTime(0)))
	r.pass(planAt(heldAfter))
	old, held := readRequestOf(t, r.store, h)
	if !held {
		t.Fatalf("no read request of %s at the held line:\n%s", h.key(), r.logs.String())
	}
	r.put(actionsCheckRun(h, "a", 9301, "900", "completed", "success", planTime(19*time.Minute)))
	r.deliverRun(h, "900", 1, "completed", "success", planTime(-time.Minute), planTime(20*time.Minute))
	r.put(completedSuite(h, "900", 2, planTime(20*time.Minute)))
	kv.onWrite(func(call int) error {
		if call > 1 {
			return errors.New("the update is refused")
		}
		return nil
	})
	r.pass(planAt(22 * time.Minute))
	tried := kv.writeCalls()
	kv.onWrite(nil)
	if still, held := readRequestOf(t, r.store, h); !held || still.Revision() != old.Revision() {
		t.Fatalf("after the refused write at the short suite's due the read request of %s is %v, want the held line's at revision %d:\n%s", h.key(), still, old.Revision(), r.logs.String())
	}
	if err := loggedError(r.logs, "checks read request not written"); err == nil || tried < 2 {
		t.Fatalf("the ask at the due tried %d writes and logged no refusal (%v), want its update refused:\n%s", tried, err, r.logs.String())
	}
	r.pass(planAt(23*time.Minute) - 1)
	if still, held := readRequestOf(t, r.store, h); !held || still.Revision() != old.Revision() {
		t.Fatalf("a millisecond before the retry the read request of %s is %v, want the held line's at revision %d", h.key(), still, old.Revision())
	}
	r.pass(planAt(23 * time.Minute))
	asked, held := readRequestOf(t, r.store, h)
	if !held || asked.Revision() == old.Revision() {
		t.Fatalf("a minute after the refused write the read request of %s is %v, want one written over the held line's at revision %d:\n%s", h.key(), asked, old.Revision(), r.logs.String())
	}
	if err := writer.DoneReading(t.Context(), answeredRead(read, old)); err != nil {
		t.Fatalf("answer the held line's request: %v", err)
	}
	if still, held := readRequestOf(t, r.store, h); !held || still.Revision() != asked.Revision() {
		t.Fatalf("Dispatch's answer of the held line's request left %v, want the retry's request at revision %d", still, asked.Revision())
	}
	if err := writer.DoneReading(t.Context(), answeredRead(read, asked)); err != nil {
		t.Fatalf("answer the retry's request: %v", err)
	}
	r.wantNoAsk(h, planAt(40*time.Minute), "before the doubling wait's ask, 20 minutes after the retry")
	r.wantReasons(h, "held", "suite_short")
}

// A request that stands for an ask serves only the dues at or before its own ask: a due the record
// learns later, whose time falls after that request's ask and before the ask that let it stand, is
// asked for at once. Suite A, whose completion GitHub never sent, is due 2 minutes after its run
// ended; its request still waits at the doubling ask 20 minutes later, and stands. Suite B's late
// deliveries then show it short, due 13 minutes after A's request and 7 minutes before that doubling
// ask, and A's completion ends A's gap: the listener writes the request again, and Dispatch's answer
// of A's request leaves the new one. The control is A's request answered before the doubling ask,
// which writes a new request: B's due comes before that request's ask, so no ask follows before the
// doubling wait's.
func TestARequestThatStoodServesNoDueLearnedAfterItsAsk(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		h        head
		answered bool
	}{
		{"A's request still waiting at the doubling ask", planHead("31"), false},
		{"A's request answered before the doubling ask", planHead("32"), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newPlanRig(t)
			h := row.h
			read := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
			writer := &Writer{store: r.store}
			answer := func(entry jetstream.KeyValueEntry, what string) {
				t.Helper()
				if err := writer.DoneReading(t.Context(), answeredRead(read, entry)); err != nil {
					t.Fatalf("answer %s: %v", what, err)
				}
			}
			r.put(actionsCheckRun(h, "a", 9311, "900", "completed", "success", planTime(9*time.Minute)))
			r.deliverRun(h, "900", 1, "completed", "success", planTime(-time.Minute), planTime(10*time.Minute))
			r.pass(planAt(12 * time.Minute))
			first, held := readRequestOf(t, r.store, h)
			if !held {
				t.Fatalf("no read request of %s at A's due:\n%s", h.key(), r.logs.String())
			}
			if row.answered {
				answer(first, "A's request")
			}
			r.pass(planAt(32 * time.Minute))
			doubled, held := readRequestOf(t, r.store, h)
			if !held || (doubled.Revision() != first.Revision()) != row.answered {
				t.Fatalf("at the doubling ask the read request of %s is %v, want a new one %t over A's at revision %d:\n%s", h.key(), doubled, row.answered, first.Revision(), r.logs.String())
			}
			r.put(actionsCheckRun(h, "b", 9312, "901", "completed", "success", planTime(22*time.Minute)))
			r.deliverRun(h, "901", 1, "completed", "success", planTime(-time.Minute), planTime(23*time.Minute))
			r.put(completedSuite(h, "901", 2, planTime(23*time.Minute)))
			r.put(completedSuite(h, "900", 1, planTime(10*time.Minute)))
			r.pass(planAt(35 * time.Minute))
			asked, held := readRequestOf(t, r.store, h)
			if row.answered {
				if !held || asked.Revision() != doubled.Revision() {
					t.Fatalf("past B's due the read request of %s is %v, want the doubling ask's at revision %d left as it is:\n%s", h.key(), asked, doubled.Revision(), r.logs.String())
				}
			} else {
				if !held || asked.Revision() == first.Revision() {
					t.Fatalf("past B's due the read request of %s is %v, want one written over A's at revision %d:\n%s", h.key(), asked, first.Revision(), r.logs.String())
				}
				answer(first, "A's request")
				if still, held := readRequestOf(t, r.store, h); !held || still.Revision() != asked.Revision() {
					t.Fatalf("Dispatch's answer of A's request left %v, want the request asked past B's due at revision %d", still, asked.Revision())
				}
			}
			answer(asked, "the newest request")
			r.wantNoAsk(h, planAt(50*time.Minute), "B's attempt read once at its due, before the doubling wait's ask")
		})
	}
}

// A check run whose end GitHub never sent, of an attempt whose workflow run completion GitHub never
// sent either, is read 2 minutes after its check suite completed in that attempt: the suite's
// completion shows that the attempt's runs ended. The control is a suite with no completion, whose
// check is read at the backstop, 2 hours after the attempt started.
func TestALostJobEndIsReadTwoMinutesAfterItsSuiteCompleted(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		h         head
		completed bool
	}{
		{"the suite completed", planHead("33"), true},
		{"no completion of the suite", planHead("34"), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newPlanRig(t)
			h := row.h
			r.put(actionsCheckRun(h, "ci", 9331, "900", "in_progress", "", planTime(0)))
			r.deliverRun(h, "900", 1, "in_progress", "", planTime(-time.Minute), planTime(0))
			if row.completed {
				r.put(completedSuite(h, "900", 1, planTime(4*time.Minute)))
				r.wantNoAsk(h, planAt(6*time.Minute)-1, "a millisecond before 2 minutes after the suite's completion")
				r.wantAsk(h, planAt(6*time.Minute), "2 minutes after the suite's completion")
				r.wantReasons(h, "run_ended")
				return
			}
			r.wantNoAsk(h, planAt(6*time.Minute), "at the other row's ask")
			r.wantNoAsk(h, planAt(119*time.Minute)-1, "a millisecond before 2 hours after the attempt started")
			r.wantAsk(h, planAt(119*time.Minute), "2 hours after the attempt started")
			r.wantReasons(h, "backstop")
		})
	}
}
