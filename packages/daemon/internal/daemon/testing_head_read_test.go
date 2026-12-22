package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/checkstatetest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// headReadTested is the head the tester of CAPTURE-1 tests in these tests, a full commit id as a
// state event names its head, and the head of the states the daemon holds; the head the record
// holds the pull request at is the readRig's own, code, the head GitHub's answers of pull request
// 86 name (cleanPull).
const headReadTested = statesHeadOne

// The log lines of the testing head read's row (testingHeadRead) these tests read: the start of
// every line it writes for an attempt that read GitHub, the line of an answer, and its line for a
// row it ends without reading.
const (
	headReadAnswered = "outbox testing head read: GitHub answered; the workflow core decides the testing move on it"
	headReadSkipped  = "outbox testing head read finished without a read"
)

// seedTestingCapture is a readRig's seed: CAPTURE-1 in testing (seedCheckStateIssue), its pull request
// 86 open at head as seedCapture records it, and the tester's claim on its row. No implementer row
// stands, so a move back starts the implementer and its start carries the task.
func seedTestingCapture(head string) func(*testing.T, *store.Pool) {
	return func(t *testing.T, pool *store.Pool) {
		t.Helper()
		records := record.NewStore()
		if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := seedCheckStateIssue(ctx, tx, records, record.Issue{Key: "CAPTURE-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: "CAPTURE-1", Project: "CAPTURE", Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}); err != nil {
				return err
			}
			if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "CAPTURE-1", Repo: "acme/widgets",
				Number: 86, Branch: "legion/CAPTURE-1", HeadSHA: head, HeadUpdatedAt: captureHeadUpdated, CheckedHead: head, Failing: []string{},
				Generation: 1, Snapshot: "settled", Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean}); err != nil {
				return err
			}
			return records.PutPhase(ctx, tx, record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleTester, Claim: captureClaim(t, "CAPTURE-1", claim.RoleTester)})
		}); err != nil {
			t.Fatalf("seed CAPTURE-1: %v", err)
		}
	}
}

// testerCompletesAtTested applies the tester's report with two passing checks
// and a third manual check whose state has not arrived.
func testerCompletesAtTested(t *testing.T, w *workflowRuntime) record.PhaseRow {
	t.Helper()
	checkstatetest.Apply(t, w.pool, "CAPTURE-1", "acme/widgets", headReadTested, 1, []intake.DispatchCheckState{
		{Check: "k1", State: "yes", Roles: []string{"tester"}},
		{Check: "k2", State: "yes", Roles: []string{"tester"}},
		{Checks: []string{"k1", "k2", "k3"}},
	}, w.handlers...)
	applyCompletion(t, w.pool, "test-complete:CAPTURE-1", intake.HandoffComplete{Generation: 1, Issue: "CAPTURE-1", Role: claim.RoleTester,
		Claim: captureClaim(t, "CAPTURE-1", claim.RoleTester), Summary: "tested", Verdict: "pass", Commit: headReadTested, HandoffRecord: "test-CAPTURE-1",
		HandoffVersion: 1, StatesSerial: new(int64(3))},
		w.handlers...)
	var tester *record.PhaseRow
	if err := store.Transact(context.Background(), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := record.NewStore().Phases(ctx, tx, "CAPTURE-1")
		for _, row := range rows {
			if row.Role == claim.RoleTester {
				tester = &row
			}
		}
		return err
	}); err != nil {
		t.Fatalf("read CAPTURE-1's tester row: %v", err)
	}
	if tester == nil || !tester.Completed() {
		t.Fatalf("CAPTURE-1's tester row after the report = %+v, want it completed", tester)
	}
	return *tester
}

// runTestingRows makes one attempt, with runner's clock at now, of each row of kind of issue due
// then, and answers how many it ran.
func runTestingRows(t *testing.T, runner *outbox, issue string, kind record.OutboxKind, now time.Time) int {
	t.Helper()
	ctx := context.Background()
	runner.now = func() time.Time { return now }
	rows, err := runner.listDue(ctx, issue, []record.OutboxKind{kind}, now)
	if err != nil {
		t.Fatalf("list the due %s rows: %v", kind, err)
	}
	for _, row := range rows {
		if err := runner.runRow(ctx, row); err != nil {
			t.Fatalf("run the %s row %d: %v", kind, row.ID, err)
		}
	}
	return len(rows)
}

// headReadNotices is how many phase-finished notices of issue the outbox holds that wait for
// waitsFor.
func headReadNotices(t *testing.T, pool *store.Pool, issue, waitsFor string) int {
	t.Helper()
	var notices int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'notice'
		and payload->>'kind' = 'phase-finished' and payload->>'waits_for' = $2`, issue, waitsFor).Scan(&notices); err != nil {
		t.Fatalf("count %s's notices waiting for %s: %v", issue, waitsFor, err)
	}
	return notices
}

// captureImplementerStartTask is the task the implementer's newest queued start of CAPTURE-1
// carries, "" for none.
func captureImplementerStartTask(t *testing.T, pool *store.Pool) string {
	t.Helper()
	var task string
	if err := pool.QueryRow(context.Background(), `select coalesce(max(payload->>'task'), '') from outbox where issue = 'CAPTURE-1'
		and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'implementer'`).Scan(&task); err != nil {
		t.Fatalf("read the implementer's start of CAPTURE-1: %v", err)
	}
	return task
}

// readQueuedHandoff makes the read the API's completion route queues once it records a worker's
// completion (handoffCompleted, of CAPTURE-1's one task), through one pass of the runtime's own
// reader (readHandedOff), and returns once done holds, read from the record.
func readQueuedHandoff(t *testing.T, rig *readRig, what string, done func() bool) {
	t.Helper()
	rig.w.handedOff = newWakeSetBy(compareTaskReads)
	rig.w.handoffCompleted("CAPTURE-1", "")
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		rig.w.readHandedOff(ctx)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the handoff reader to stop", ended)
	}()
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, what, done)
}

// The handoff's ordinary read follows the tester's cleanup commit. It still
// cannot advance the testing step while a manual check has no state there.
func TestATestersCleanupHeadStillWaitsForItsManualCheck(t *testing.T) {
	t.Parallel()
	atCleanup := pullAnswer{body: `{"number":86,"state":"open","updated_at":"2026-12-01T00:00:00Z","base":{"ref":"main","sha":"` + answeredBase +
		`"},"head":{"ref":"legion/CAPTURE-1","sha":"` + headReadTested + `"},"mergeable":true,"mergeable_state":"clean"}`}
	rig := newReadRig(t, seedTestingCapture("code"), func(int32) pullAnswer { return atCleanup })
	tester := testerCompletesAtTested(t, rig.w)
	if at, _ := capturePhase(t, rig.pool); at != phase.Testing {
		t.Fatalf("CAPTURE-1 stands in %s after the tester's report at its cleanup head, want testing: k3 has no state", at)
	}
	if task := captureImplementerStartTask(t, rig.pool); task != "" {
		t.Fatalf("the report queued the implementer's start %q, want none", task)
	}

	readQueuedHandoff(t, rig, "the handoff's read to record the pull request at the tested head", func() bool {
		_, pr := capturePhase(t, rig.pool)
		return pr.HeadSHA == headReadTested && pr.StateReadAt.After(tester.CompletedAt)
	})
	if at, _ := capturePhase(t, rig.pool); at != phase.Testing {
		t.Fatalf("CAPTURE-1 stands in %s after the handoff's read found the tested head, want testing: k3 has no state", at)
	}
	if task := captureImplementerStartTask(t, rig.pool); task != "" {
		t.Fatalf("the handoff's read queued the implementer's start %q, want none", task)
	}

	checkstatetest.Apply(t, rig.pool, "CAPTURE-1", "acme/widgets", headReadTested, 4, []intake.DispatchCheckState{
		{Check: "k3", State: "yes", Roles: []string{"tester"}, Checks: []string{"k1", "k2", "k3"}},
	}, rig.w.handlers...)
	if at, _ := capturePhase(t, rig.pool); at != phase.Reviewing {
		t.Fatalf("CAPTURE-1 stands in %s after k3's success at the tested head, want reviewing", at)
	}
}

// Tasks a and b run independently in implementing and testing. Task c waits
// for both, so the plan has one final task. The old read belongs to b's PR.
func seedTwoTaskCapture(t *testing.T, pool *store.Pool) {
	t.Helper()
	records := record.NewStore()
	issue := record.Issue{Key: "CAPTURE-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "CAPTURE-1", Project: "CAPTURE", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}
	version := record.PlanVersion{Issue: issue.Key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: mustClaimToken(t, issue.Key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
	tasks := []record.PlanTask{
		{Issue: issue.Key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do a.", State: record.TaskRunning,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
		{Issue: issue.Key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Do b.", State: record.TaskRunning,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
		{Issue: issue.Key, Generation: 1, Task: "c", PlanVersion: 1, BlockText: "Finish a and b.", State: record.TaskWaiting, Needs: []string{"a", "b"}},
	}
	steps := []record.PlanStep{
		{Issue: issue.Key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Issue: issue.Key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
		{Issue: issue.Key, Generation: 1, Task: "b", Position: 2, Role: "tester", Type: "testing", Agent: "tester"},
		{Issue: issue.Key, Generation: 1, Task: "c", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-3"},
	}
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
			return err
		}
		if err := seedRunningPlan(ctx, tx, records, version, tasks, steps, nil, nil); err != nil {
			return err
		}
		branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, issue.Key, 1, "b"))
		if err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: issue.Key, Repo: "acme/widgets",
			Number: 86, Branch: branch, Base: "main", HeadSHA: "code", HeadUpdatedAt: captureHeadUpdated, Failing: []string{}, Generation: 1}); err != nil {
			return err
		}
		_, err = seedIssueAt(ctx, tx, records, issue, phase.Implementing)
		return err
	}); err != nil {
		t.Fatalf("seed CAPTURE-1 on two tasks: %v", err)
	}
}

// A testing head read left in the outbox before the upgrade follows its task,
// not the issue phase. Task b is in testing while task a keeps the issue in
// implementing. The new daemon still drains the old read for task b.
func TestATestingHeadReadOfATaskInTestingReadsWhileAnotherTaskImplements(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newReadRig(t, seedTwoTaskCapture, func(int32) pullAnswer { return cleanPull })
	if at, _ := capturePhase(t, rig.pool); at != phase.Implementing {
		t.Fatalf("CAPTURE-1 stands in %s, want implementing from task a: the case's own premise", at)
	}
	var standing phase.Phase
	if err := store.TransactWith(ctx, rig.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		pr, err := records.PullRequestRowByNumber(ctx, tx, "acme/widgets", 86)
		if err != nil || pr == nil {
			return fmt.Errorf("read pull request 86: %v (recorded %t)", err, pr != nil)
		}
		standing, _, _, _, _, err = workflow.StandingOfPullRequest(ctx, records, tx, *pr)
		return err
	}); err != nil {
		t.Fatalf("read where pull request 86's task stands: %v", err)
	}
	if standing != phase.Testing {
		t.Fatalf("pull request 86's task stands in %s, want testing from task b: the case's own premise", standing)
	}

	payload := record.TestingHeadRead{TestingWait: record.TestingWait{Task: "b", Entry: 1, CompletedAt: captureHeadUpdated.Add(time.Minute),
		Record: "test-CAPTURE-1", Serial: 3, Tested: headReadTested, Repo: "acme/widgets", Number: 86}}
	if err := rig.runner.testingHeadRead(ctx, record.OutboxRow{ID: 1, Issue: "CAPTURE-1"}, payload); err != nil {
		t.Fatalf("run task b's testing head read: %v", err)
	}
	if skipped := rig.lines(t, headReadSkipped); len(skipped) != 0 {
		t.Fatalf("the row finished without a read, why %q, want a read: task b stands in testing", fmt.Sprint(skipped[0]["why"]))
	}
	if got := rig.reads.Load(); got != 1 {
		t.Fatalf("GitHub was read %d times, want once", got)
	}
	if answered := rig.lines(t, headReadAnswered); len(answered) != 1 || answered[0]["readHead"] != "code" {
		t.Fatalf("the row logged answers %v, want one at head code", answered)
	}
}

// waitBoundCapture is a workflow that keeps each bound of a testing move's wait applied to it, and
// changes nothing.
type waitBoundCapture struct{ applied []intake.TestingWaitBound }

func (c *waitBoundCapture) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if bound, ok := fact.(intake.TestingWaitBound); ok {
		c.applied = append(c.applied, bound)
	}
	return intake.Result{}, nil
}

// A bound of a testing move's wait (record.TestingWaitBound) that a stopped daemon left in the
// outbox is run by the next one: it applies the workflow's fact once, carrying every field of the
// row and the row itself, and the same row run again applies nothing more, since the fact's event
// id names the row.
func TestATestingWaitBoundRowAppliesItsFactOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", LastDispatchSeq: 1})
	completedAt := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	payload := fmt.Sprintf(`{"task":"default","entry":2,"record":"test-1","serial":3,"tested":"abc","completed_at":%q}`, completedAt.Format(time.RFC3339Nano))
	var id int64
	if err := pool.QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ($1, 'LEGION-208', $2::jsonb, 0, now(), '') returning id`,
		string(record.OutboxKindTestingWaitBound), payload).Scan(&id); err != nil {
		t.Fatalf("insert the row a stopped daemon left: %v", err)
	}
	capture := &waitBoundCapture{}
	runner := &outbox{pool: pool, records: records, log: quietLogger(), handlers: []intake.Handler{capture}}
	row := record.OutboxRow{ID: id, Kind: record.OutboxKindTestingWaitBound, Issue: "LEGION-208", Payload: json.RawMessage(payload)}
	for range 2 {
		if err := runner.execute(ctx, row); err != nil {
			t.Fatalf("run the bound row: %v", err)
		}
	}
	want := intake.TestingWaitBound{Issue: "LEGION-208", Row: id,
		Wait: record.TestingWait{Task: "default", Record: "test-1", Tested: "abc", Serial: 3, Entry: 2, CompletedAt: completedAt}}
	if len(capture.applied) != 1 || capture.applied[0] != want {
		t.Fatalf("the bound row run twice applied %+v, want %+v once", capture.applied, want)
	}
}

// The runner delivers the bound of a testing move's wait. ACME-1's tester reports at its head with
// test record serial 3 and no state event held, so the move waits for the fence: the report queues
// one testing_wait_bound row, due workflow.StrandedReleaseWake after the report, and nothing tells
// the bound before then. When the row comes due the runner applies its fact through the daemon's
// engine, and the owner's notice of the unmet fence is queued: the tester's phase-finished notice of
// testing, at the tested head, naming the test record and its serial.
func TestTheRunnerDeliversTheTestingWaitBound(t *testing.T) {
	t.Parallel()
	pool, w := checkStatesRig(t, &stateLogs{})
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := seedCheckStateIssue(ctx, tx, records, acmeIssue("ACME-1", phase.Testing, "in_progress")); err != nil {
			return err
		}
		return openAt(ctx, tx, records, "ACME-1", 70, statesHeadOne)
	})
	testerCompletes(t, w, "ACME-1", statesHeadOne, 3)
	if got := readIssue(t, pool, "ACME-1").Phase; got != phase.Testing {
		t.Fatalf("ACME-1 stands in %s after its tester's report, want testing: the move waits for the fence", got)
	}
	reported := catchUpClock()
	due := reported.Add(workflow.StrandedReleaseWake)
	var queuedAt time.Time
	if err := pool.QueryRow(context.Background(), `select next_at from outbox where issue = 'ACME-1' and kind = $1`,
		string(record.OutboxKindTestingWaitBound)).Scan(&queuedAt); err != nil {
		t.Fatalf("read ACME-1's testing_wait_bound row: %v", err)
	}
	if !queuedAt.Equal(due) {
		t.Fatalf("the testing_wait_bound row is due at %s, want %s, StrandedReleaseWake after the report at %s", queuedAt, due, reported)
	}

	runner := secondReadRunner(w)
	if ran := runTestingRows(t, runner, "ACME-1", record.OutboxKindTestingWaitBound, due.Add(-time.Second)); ran != 0 {
		t.Fatalf("%d bound rows ran a second before the bound, want none", ran)
	}
	if got := headReadNotices(t, pool, "ACME-1", "fence-unmet"); got != 0 {
		t.Fatalf("before its bound the outbox holds %d notices of the unmet fence, want none", got)
	}
	if ran := runTestingRows(t, runner, "ACME-1", record.OutboxKindTestingWaitBound, due); ran != 1 {
		t.Fatalf("%d bound rows ran at the bound, want one", ran)
	}
	var told []record.Notice
	for _, notice := range noticesOfKind(t, pool, "ACME-1", "phase-finished") {
		if notice.Role == claim.RoleTester && notice.WaitsFor == "fence-unmet" {
			told = append(told, notice)
		}
	}
	if len(told) != 1 || told[0].Phase != phase.Testing || told[0].Head != statesHeadOne ||
		!strings.Contains(told[0].Reason, "test-ACME-1") || !strings.Contains(told[0].Reason, "serial 3") {
		t.Fatalf("at the bound the owner was told %+v, want one tester's notice of testing at %s naming test-ACME-1 and serial 3", told, statesHeadOne)
	}
	if got := readIssue(t, pool, "ACME-1").Phase; got != phase.Testing {
		t.Fatalf("ACME-1 stands in %s after the bound, want testing: nothing moves on the bound alone", got)
	}
}

// waitBoundsLoad is a handler that loads the workflow core's state of issue in the fact's own
// transaction, as the core's runner loads it for a testing event, and keeps the pending bounds the
// load holds (workflow.State.WaitBounds).
type waitBoundsLoad struct {
	core  workflowcore.Core
	issue string
	waits []coreworkflow.TestingWait
}

func (l *waitBoundsLoad) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	s, err := l.core.Load(ctx, tx, l.issue, coreworkflow.Event{Kind: coreworkflow.EventTesting}, corerun.Kept[coreworkflow.Effect]{})
	l.waits = s.WaitBounds
	return intake.Result{}, err
}

// The fact the wait-bound runner applies marks its row's event processed under the outbox source
// (record.TestingWaitBoundEventID), so a load in a later fact, while the outbox has not finished the
// row, holds no such wait among the core's pending bounds. The control is the same load before the
// bound fires, which holds the report's wait.
func TestTheRunnersBoundFactLeavesItsWaitOutOfALaterLoad(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, w := checkStatesRig(t, &stateLogs{})
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := seedCheckStateIssue(ctx, tx, records, acmeIssue("ACME-1", phase.Testing, "in_progress")); err != nil {
			return err
		}
		return openAt(ctx, tx, records, "ACME-1", 70, statesHeadOne)
	})
	testerCompletes(t, w, "ACME-1", statesHeadOne, 3)
	row := record.OutboxRow{Kind: record.OutboxKindTestingWaitBound, Issue: "ACME-1"}
	if err := pool.QueryRow(ctx, `select id, payload from outbox where issue = 'ACME-1' and kind = $1`,
		string(record.OutboxKindTestingWaitBound)).Scan(&row.ID, &row.Payload); err != nil {
		t.Fatalf("read ACME-1's testing_wait_bound row: %v", err)
	}
	decoded, err := record.DecodeOutboxPayload(row)
	if err != nil {
		t.Fatalf("decode ACME-1's testing_wait_bound row: %v", err)
	}
	bound := decoded.(record.TestingWaitBound)
	loads := 0
	pending := func() []coreworkflow.TestingWait {
		t.Helper()
		loads++
		load := &waitBoundsLoad{core: workflowcore.New(record.NewStore(), w.engine), issue: "ACME-1"}
		applyFact(t, w.pool, "controller", fmt.Sprintf("later-fact-%d", loads), intake.ControllerTick{}, load)
		return load.waits
	}
	if waits := pending(); len(waits) != 1 || waits[0].Record != "test-ACME-1" || waits[0].Serial != 3 || waits[0].Tested != statesHeadOne {
		t.Fatalf("a load before the bound fires holds the pending bounds %+v, want the report's one wait: the case's control", waits)
	}

	if err := secondReadRunner(w).testingWaitBound(ctx, row, bound); err != nil {
		t.Fatalf("run the bound of row %d: %v", row.ID, err)
	}
	var processed, queued int
	if err := pool.QueryRow(ctx, `select count(*) from processed_events where source = 'outbox' and event_id = $1`,
		record.TestingWaitBoundEventID("ACME-1", row.ID)).Scan(&processed); err != nil {
		t.Fatalf("read the bound's processed event: %v", err)
	}
	if err := pool.QueryRow(ctx, `select count(*) from outbox where id = $1`, row.ID).Scan(&queued); err != nil {
		t.Fatalf("read the bound's row: %v", err)
	}
	if processed != 1 || queued != 1 {
		t.Fatalf("after the runner's bound, %d processed events name the row and %d rows stand, want one of each: the fact applied, the row not finished",
			processed, queued)
	}
	if waits := pending(); len(waits) != 0 {
		t.Fatalf("a load in a later fact after the bound fired holds the pending bounds %+v, want none", waits)
	}
}
