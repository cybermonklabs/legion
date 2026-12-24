package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/checkstatetest"
	"github.com/sjawhar/legion/daemon/internal/claim"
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
	headReadLine     = "outbox testing head read:"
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

// testerCompletesAtTested applies, through w's handlers, the state events of CAPTURE-1's checks at
// headReadTested, serials 1 to 3: k1 and k2 yes from the tester, and k3 a CI check whose run has not
// completed; then the tester's report at headReadTested as the completion route applies it, its test
// record naming serial 3 and the verdict pass the route requires. It answers the tester's row as
// the report left it.
func testerCompletesAtTested(t *testing.T, w *workflowRuntime) record.PhaseRow {
	t.Helper()
	checkstatetest.Apply(t, w.pool, "CAPTURE-1", "acme/widgets", headReadTested, 1, []intake.DispatchCheckState{
		{Check: "k1", State: "yes", Roles: []string{"tester"}},
		{Check: "k2", State: "yes", Roles: []string{"tester"}},
		{Check: "k3", State: "no", Reason: "no_result", CICase: "not_completed"},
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

// runTestingHeadReads makes one attempt, with runner's clock at now, of each testing head read of
// CAPTURE-1 due then, and answers how many it ran.
func runTestingHeadReads(t *testing.T, runner *outbox, now time.Time) int {
	t.Helper()
	return runTestingRows(t, runner, "CAPTURE-1", record.OutboxKindTestingHeadRead, now)
}

// testingHeadReadRow is CAPTURE-1's testing head read waiting in the outbox: when it is due and how
// often it has run, and whether there is one.
func testingHeadReadRow(t *testing.T, pool *store.Pool) (due time.Time, attempts int, found bool) {
	t.Helper()
	err := pool.QueryRow(context.Background(), `select next_at, attempts from outbox where issue = 'CAPTURE-1' and kind = $1`,
		string(record.OutboxKindTestingHeadRead)).Scan(&due, &attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, 0, false
	}
	if err != nil {
		t.Fatalf("read the testing head read's row: %v", err)
	}
	return due, attempts, true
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

// movedBackNaming fails unless CAPTURE-1 stands in implementing with its implementer's task naming
// k3, the tested head and the head the pull request moved to.
func movedBackNaming(t *testing.T, pool *store.Pool, movedTo string) {
	t.Helper()
	if at, _ := capturePhase(t, pool); at != phase.Implementing {
		t.Fatalf("CAPTURE-1 stands in %s, want implementing", at)
	}
	if task := captureImplementerStartTask(t, pool); !strings.Contains(task, "k3") || !strings.Contains(task, headReadTested) || !strings.Contains(task, movedTo) {
		t.Fatalf("the implementer's task = %q, want it to name k3, the tested head %s and %s", task, headReadTested, movedTo)
	}
}

// A tester reported CAPTURE-1's testing at headReadTested, where k3, a CI check, has not ended,
// while the record holds the pull request at code, and no read of the pull request was sent after
// the report: the move waits, and the report wrote the testing head read
// (record.TestingHeadRead) that makes sure such a read is made. Its row reads GitHub once and the
// workflow core decides on the answer: code, sent after the report, sends the task back. A read
// already sent after the report finishes the row with no call. A failed read is read again
// after the runtime's wait, five attempts in all; after the fifth the row tells the architect, once,
// that the move could not read the pull request, keeps the task in testing and hands the pull
// request to the merge-state reads. A row a stopped daemon left is read by the next one.
func TestATestingHeadReadRowReadsGitHubUntilItDecidesOrItsBound(t *testing.T) {
	t.Parallel()

	// completes is the rig whose GitHub answers each read of pull request 86 as answer says, with
	// the tester's report applied, and the moment its row is due and more: the rows' clock.
	completes := func(t *testing.T, answer func(read int32) pullAnswer) (*readRig, record.PhaseRow, time.Time) {
		t.Helper()
		rig := newReadRig(t, seedTestingCapture("code"), answer)
		tester := testerCompletesAtTested(t, rig.w)
		if at, _ := capturePhase(t, rig.pool); at != phase.Testing {
			t.Fatalf("CAPTURE-1 stands in %s after the report, want testing: the case's own premise", at)
		}
		if _, _, found := testingHeadReadRow(t, rig.pool); !found {
			t.Fatal("the report queued no testing head read: the case's own premise")
		}
		return rig, tester, tester.CompletedAt.Add(time.Minute)
	}

	t.Run("a read at the recorded head sends the task back", func(t *testing.T) {
		t.Parallel()
		rig, _, at := completes(t, func(int32) pullAnswer { return cleanPull })
		if ran := runTestingHeadReads(t, rig.runner, at); ran != 1 {
			t.Fatalf("%d testing head reads ran, want one", ran)
		}
		if got := rig.reads.Load(); got != 1 {
			t.Fatalf("GitHub was read %d times, want once", got)
		}
		if _, _, found := testingHeadReadRow(t, rig.pool); found {
			t.Fatal("the testing head read's row is still queued, want it finished on GitHub's answer")
		}
		movedBackNaming(t, rig.pool, "code")
	})

	t.Run("a read already made finishes the row with no call", func(t *testing.T) {
		t.Parallel()
		rig, tester, at := completes(t, func(int32) pullAnswer { return cleanPull })
		recordCapture(t, rig.pool, func(pr *record.PullRequest) {
			pr.SentRead = &record.SentRead{Head: "code", At: tester.CompletedAt.Add(time.Second)}
		})
		if ran := runTestingHeadReads(t, rig.runner, at); ran != 1 {
			t.Fatalf("%d testing head reads ran, want one", ran)
		}
		if got := rig.reads.Load(); got != 0 {
			t.Fatalf("GitHub was read %d times, want none", got)
		}
		if _, _, found := testingHeadReadRow(t, rig.pool); found {
			t.Fatal("the testing head read's row is still queued, want it finished")
		}
		skipped := rig.lines(t, headReadSkipped)
		if len(skipped) != 1 || !strings.Contains(fmt.Sprint(skipped[0]["why"]), "after the tester's completion") {
			t.Fatalf("the row logged %v, want one line naming the read sent after the completion", skipped)
		}
		if lines := rig.lines(t, headReadLine); len(lines) != 0 {
			t.Fatalf("the row logged reads %v, want none", lines)
		}
	})

	t.Run("a failed read reads again", func(t *testing.T) {
		t.Parallel()
		rig, _, at := completes(t, func(read int32) pullAnswer {
			if read <= 2 {
				return unavailablePull
			}
			return cleanPull
		})
		for attempt := 1; attempt <= 3; attempt++ {
			if ran := runTestingHeadReads(t, rig.runner, at); ran != 1 {
				t.Fatalf("attempt %d ran %d testing head reads, want one", attempt, ran)
			}
			if got := rig.reads.Load(); got != int32(attempt) {
				t.Fatalf("GitHub was read %d times after attempt %d, want one read an attempt", got, attempt)
			}
			due, attempts, found := testingHeadReadRow(t, rig.pool)
			if attempt < 3 {
				if !found || attempts != attempt || !due.Equal(at.Add(rig.w.mergeStateWait())) {
					t.Fatalf("after attempt %d the row is queued %t, due %s after %d attempts; want it due the runtime's wait on, %s",
						attempt, found, due, attempts, at.Add(rig.w.mergeStateWait()))
				}
				if stands, _ := capturePhase(t, rig.pool); stands != phase.Testing {
					t.Fatalf("CAPTURE-1 stands in %s after the failed attempt %d, want testing", stands, attempt)
				}
				at = at.Add(time.Minute)
				continue
			}
			if found {
				t.Fatalf("after the third attempt the row is queued after %d attempts, want it finished on GitHub's answer", attempts)
			}
		}
		answered := rig.lines(t, headReadAnswered)
		if len(answered) != 1 || fmt.Sprint(answered[0]["attempt"]) != "3" {
			t.Fatalf("the row logged answers %v, want one, at attempt 3", answered)
		}
		movedBackNaming(t, rig.pool, "code")
	})

	t.Run("the bound tells the architect and keeps the step", func(t *testing.T) {
		t.Parallel()
		rig, _, at := completes(t, func(int32) pullAnswer { return unavailablePull })
		var follows []record.PullRequest
		rig.runner.queueMergeStateFollow = func(follow *record.PullRequest) { follows = append(follows, *follow) }
		for attempt := 1; attempt <= mergeStateLadderReads; attempt++ {
			if ran := runTestingHeadReads(t, rig.runner, at); ran != 1 {
				t.Fatalf("attempt %d ran %d testing head reads, want one", attempt, ran)
			}
			at = at.Add(time.Minute)
		}
		if got := rig.reads.Load(); got != mergeStateLadderReads {
			t.Fatalf("GitHub was read %d times, want %d", got, mergeStateLadderReads)
		}
		if _, attempts, found := testingHeadReadRow(t, rig.pool); found {
			t.Fatalf("after the last attempt the row is queued after %d attempts, want it finished", attempts)
		}
		if stands, _ := capturePhase(t, rig.pool); stands != phase.Testing {
			t.Fatalf("CAPTURE-1 stands in %s after the bound, want testing", stands)
		}
		if task := captureImplementerStartTask(t, rig.pool); task != "" {
			t.Fatalf("the bound queued the implementer's start %q, want none", task)
		}
		if got := headReadNotices(t, rig.pool, "CAPTURE-1", "head-unread"); got != 1 {
			t.Fatalf("the outbox holds %d notices of a move that could not read the pull request, want one", got)
		}
		if len(follows) != 1 || follows[0].Repo != "acme/widgets" || follows[0].Number != 86 || follows[0].HeadSHA != "code" {
			t.Fatalf("the merge-state reads were handed %+v, want pull request 86 at code once", follows)
		}
	})

	t.Run("a row a stopped daemon left is read by the next one", func(t *testing.T) {
		t.Parallel()
		rig, tester, at := completes(t, func(int32) pullAnswer { return cleanPull })
		queued := issueRowsOf(t, rig.pool, "CAPTURE-1", record.OutboxKindTestingHeadRead)
		if len(queued) != 1 {
			t.Fatalf("the report queued %d testing head reads, want one: the case's own premise", len(queued))
		}
		var wait record.TestingWait
		if err := json.Unmarshal(queued[0], &wait); err != nil {
			t.Fatalf("decode the report's read: %v", err)
		}
		if _, err := rig.pool.Exec(context.Background(), `delete from outbox where issue = 'CAPTURE-1' and kind = $1`, string(record.OutboxKindTestingHeadRead)); err != nil {
			t.Fatalf("delete the report's own row: %v", err)
		}
		payload := fmt.Sprintf(`{"task":%q,"entry":%d,"record":"test-CAPTURE-1","serial":3,"tested":%q,"completed_at":%q,"repo":"acme/widgets","number":86}`,
			wait.Task, wait.Entry, headReadTested, tester.CompletedAt.UTC().Format(time.RFC3339Nano))
		if _, err := rig.pool.Exec(context.Background(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, 'CAPTURE-1', $2::jsonb, 0, $3, '')`, string(record.OutboxKindTestingHeadRead), payload, tester.CompletedAt.Add(30*time.Second)); err != nil {
			t.Fatalf("insert the row a stopped daemon left: %v", err)
		}
		next := readRuntime(rig.pool, rig.w.githubAPI, slog.New(slog.NewJSONHandler(rig.logs, nil)))
		next.mergeStateRetry = readRigWait
		if ran := runTestingHeadReads(t, secondReadRunner(next), at); ran != 1 {
			t.Fatalf("%d testing head reads ran on the next daemon, want one", ran)
		}
		if got := rig.reads.Load(); got != 1 {
			t.Fatalf("GitHub was read %d times, want once", got)
		}
		movedBackNaming(t, rig.pool, "code")
	})
}

// issueRowsOf is the payload of each row of kind issue's outbox holds, oldest first.
func issueRowsOf(t *testing.T, pool *store.Pool, issue string, kind record.OutboxKind) []json.RawMessage {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload from outbox where issue = $1 and kind = $2 order by id`, issue, string(kind))
	if err != nil {
		t.Fatalf("read %s's %s rows: %v", issue, kind, err)
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[json.RawMessage])
	if err != nil {
		t.Fatalf("read %s's %s rows: %v", issue, kind, err)
	}
	return payloads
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

// The tester reports at its cleanup head, headReadTested, which the record has not reached: it
// holds the pull request at code. The daemon holds k1 and k2 yes and k3, a CI check, not ended at
// headReadTested. The move does not send the task back for code, a head no read after the report
// showed: the issue stays in testing and no implementer starts. The runtime's own read of the pull
// request that the report queues (handoffCompleted, readHandedOff) finds it at headReadTested,
// follows that head (followHead applies the synchronize), and the issue stays in testing, k3 not
// ended at the head the tester tested. k3's success there then moves the issue to reviewing.
func TestATestersCompletionAtItsCleanupHeadWaitsForTheHandoffRead(t *testing.T) {
	t.Parallel()
	atCleanup := pullAnswer{body: `{"number":86,"state":"open","updated_at":"2026-12-01T00:00:00Z","base":{"ref":"main","sha":"` + answeredBase +
		`"},"head":{"ref":"legion/CAPTURE-1","sha":"` + headReadTested + `"},"mergeable":true,"mergeable_state":"clean"}`}
	rig := newReadRig(t, seedTestingCapture("code"), func(int32) pullAnswer { return atCleanup })
	tester := testerCompletesAtTested(t, rig.w)
	if at, _ := capturePhase(t, rig.pool); at != phase.Testing {
		t.Fatalf("CAPTURE-1 stands in %s after the tester's report at its cleanup head, want testing: no read after the report showed code", at)
	}
	if task := captureImplementerStartTask(t, rig.pool); task != "" {
		t.Fatalf("the report queued the implementer's start %q, want none", task)
	}

	readQueuedHandoff(t, rig, "the handoff's read to record the pull request at the tested head", func() bool {
		_, pr := capturePhase(t, rig.pool)
		return pr.HeadSHA == headReadTested && pr.StateReadAt.After(tester.CompletedAt)
	})
	if at, _ := capturePhase(t, rig.pool); at != phase.Testing {
		t.Fatalf("CAPTURE-1 stands in %s after the handoff's read found the tested head, want testing: k3 has not ended there", at)
	}
	if task := captureImplementerStartTask(t, rig.pool); task != "" {
		t.Fatalf("the handoff's read queued the implementer's start %q, want none", task)
	}

	checkstatetest.Apply(t, rig.pool, "CAPTURE-1", "acme/widgets", headReadTested, 4, []intake.DispatchCheckState{
		{Check: "k3", State: "yes", CICase: "success", Roles: []string{"ci"}, Checks: []string{"k1", "k2", "k3"}},
	}, rig.w.handlers...)
	if at, _ := capturePhase(t, rig.pool); at != phase.Reviewing {
		t.Fatalf("CAPTURE-1 stands in %s after k3's success at the tested head, want reviewing", at)
	}
}

// The tester reports at headReadTested while the record holds the pull request at code, a head
// the tester did not test, and k3, a CI check, has not ended at headReadTested. The issue stays in
// testing and the tester's notice waits for the head. The runtime's own read of the pull request
// that the report queues (handoffCompleted, readHandedOff) finds it still at code, which follows
// no head, and the read, answered after the report, decides: the issue goes back to implementing,
// its task naming k3, headReadTested and code. Between the report and that move the daemon applied
// one fact, the read's own: no state event and nothing else.
func TestATestersCompletionAtAFormerHeadGoesBackOnItsQueuedRead(t *testing.T) {
	t.Parallel()
	rig := newReadRig(t, seedTestingCapture("code"), func(int32) pullAnswer { return cleanPull })
	tester := testerCompletesAtTested(t, rig.w)
	if at, _ := capturePhase(t, rig.pool); at != phase.Testing {
		t.Fatalf("CAPTURE-1 stands in %s after the tester's report, want testing: no read after the report showed code", at)
	}
	if got := headReadNotices(t, rig.pool, "CAPTURE-1", "head"); got != 1 {
		t.Fatalf("the outbox holds %d notices of a move that waits for the head, want the tester's one", got)
	}
	const processed = `select source || ':' || event_id from processed_events order by 1`
	before := textRows(t, rig.pool, processed)

	readQueuedHandoff(t, rig, "the handoff's read to send the task back", func() bool {
		at, _ := capturePhase(t, rig.pool)
		return at == phase.Implementing
	})
	movedBackNaming(t, rig.pool, "code")
	if _, pr := capturePhase(t, rig.pool); pr.HeadSHA != "code" || !pr.StateReadAt.After(tester.CompletedAt) {
		t.Fatalf("the record holds the pull request at %s read at %s, want code read after the report at %s", pr.HeadSHA, pr.StateReadAt, tester.CompletedAt)
	}
	var applied []string
	for _, id := range textRows(t, rig.pool, processed) {
		if !slices.Contains(before, id) {
			applied = append(applied, id)
		}
	}
	if len(applied) != 1 || !strings.HasPrefix(applied[0], "github:mergeability:") {
		t.Fatalf("between the report and the move the daemon applied %v, want the read's own mergeability alone", applied)
	}
}

// twoTaskCapture is a readRig's seed: CAPTURE-1 on a plan of two running tasks, a at its
// implementer's step and b at its second step, of type testing, whose role is testRole, so the issue
// stands in implementing from a while b stands at its testing step, and b's pull request 86 open at
// head code on b's own branch. A third task, m, needs both and waits: an issue merges from the one
// task of its plan that no task needs, so the loader holds a plan of two such tasks.
func twoTaskCapture(testRole string) func(*testing.T, *store.Pool) {
	return func(t *testing.T, pool *store.Pool) {
		t.Helper()
		seedTwoTaskCapture(t, pool, testRole)
	}
}

func seedTwoTaskCapture(t *testing.T, pool *store.Pool, testRole string) {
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
		{Issue: issue.Key, Generation: 1, Task: "m", PlanVersion: 1, BlockText: "Merge a and b.", Needs: []string{"a", "b"}, Merges: true,
			State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: issue.Key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Issue: issue.Key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
		{Issue: issue.Key, Generation: 1, Task: "b", Position: 2, Role: testRole, Type: "testing", Agent: claim.Agent(testRole)},
		{Issue: issue.Key, Generation: 1, Task: "m", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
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

// A testing head read is judged by where its pull request's own task stands, not by the issue's
// own phase: on a plan of two tasks task b stands at its testing step, its tester having tested
// headReadTested while the record holds b's pull request at code, and task a keeps the issue in
// implementing. The read reads GitHub once and applies the answer; it does not finish with the
// issue's implementing as its reason. The testing step is the built-in tester's, which stands in
// testing, or a role the plan defines with the type testing, which stands at phase step: the row
// reads for both (workflow.TestingStepOfPullRequest). The case reads only the row's own judgement
// and read, so it seeds no tester's report for the core to decide on.
func TestATestingHeadReadOfATaskInTestingReadsWhileAnotherTaskImplements(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		role     string
		standing phase.Phase
	}{
		{role: "tester", standing: phase.Testing},
		{role: "checker", standing: phase.Step},
	} {
		t.Run(tc.role, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newReadRig(t, twoTaskCapture(tc.role), func(int32) pullAnswer { return cleanPull })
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
			if standing != tc.standing {
				t.Fatalf("pull request 86's task stands in %s, want %s from task b's step of %s: the case's own premise", standing, tc.standing, tc.role)
			}

			payload := record.TestingHeadRead{TestingWait: record.TestingWait{Task: "b", Entry: 1, CompletedAt: captureHeadUpdated.Add(time.Minute),
				Record: "test-CAPTURE-1", Serial: 3, Tested: headReadTested, Repo: "acme/widgets", Number: 86}}
			if err := rig.runner.testingHeadRead(ctx, record.OutboxRow{ID: 1, Issue: "CAPTURE-1"}, payload); err != nil {
				t.Fatalf("run task b's testing head read: %v", err)
			}
			if skipped := rig.lines(t, headReadSkipped); len(skipped) != 0 {
				t.Fatalf("the row finished without a read, why %q, want a read: task b stands at its testing step", fmt.Sprint(skipped[0]["why"]))
			}
			if got := rig.reads.Load(); got != 1 {
				t.Fatalf("GitHub was read %d times, want once", got)
			}
			if answered := rig.lines(t, headReadAnswered); len(answered) != 1 || answered[0]["readHead"] != "code" {
				t.Fatalf("the row logged answers %v, want one at head code", answered)
			}
		})
	}
}

// mergingTestingCapture is a readRig's seed: CAPTURE-1 on a plan of two running tasks, a at its
// implementer's step and b, which needs a and so is the task that merges, at its second step, of
// type testing, whose role is checker; and pull request 86 open at head code on a branch no task
// holds, so the record reads the pull request as no task's (record.PullRequest.Task ""). With
// branched the tasks hold their branches and the pull request stands on another of the issue's,
// as one of an earlier run does; without it no task row holds a branch and the pull request
// stands on the issue's own, which both started tasks hold between them. A fact of such a pull
// request moves the task that merges (workflow's pullRequestScopeIn), which is b.
func mergingTestingCapture(branched bool) func(*testing.T, *store.Pool) {
	return func(t *testing.T, pool *store.Pool) {
		t.Helper()
		seedMergingTestingCapture(t, pool, branched)
	}
}

func seedMergingTestingCapture(t *testing.T, pool *store.Pool, branched bool) {
	t.Helper()
	records := record.NewStore()
	issue := record.Issue{Key: "CAPTURE-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "CAPTURE-1", Project: "CAPTURE", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}
	version := record.PlanVersion{Issue: issue.Key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: mustClaimToken(t, issue.Key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
	tasks := []record.PlanTask{
		{Issue: issue.Key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do a.", State: record.TaskRunning,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
		{Issue: issue.Key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Do b.", Needs: []string{"a"}, State: record.TaskRunning,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
	}
	steps := []record.PlanStep{
		{Issue: issue.Key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Issue: issue.Key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
		{Issue: issue.Key, Generation: 1, Task: "b", Position: 2, Role: "checker", Type: "testing", Agent: claim.Agent("checker")},
	}
	branch := claim.IssueBranch(issue.Key)
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
			return err
		}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		if branched {
			for _, task := range tasks {
				if _, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, issue.Key, 1, task.Task)); err != nil {
					return err
				}
			}
			branch = claim.TaskBranch(issue.Key, "gone")
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: issue.Key, Repo: "acme/widgets",
			Number: 86, Branch: branch, Base: "main", HeadSHA: "code", HeadUpdatedAt: captureHeadUpdated, Failing: []string{}, Generation: 1}); err != nil {
			return err
		}
		_, err := seedIssueAt(ctx, tx, records, issue, phase.Implementing)
		return err
	}); err != nil {
		t.Fatalf("seed CAPTURE-1 on a plan whose merging task stands at a testing step: %v", err)
	}
}

// The testing head read judges its row on the task the workflow moves the pull request's facts on,
// and that task is not always the one the record names for the pull request: where no task of the
// plan holds the branch the pull request stands on, the record names none and the workflow reads
// the fact on the task that merges. Here that task, b, stands at a step of type testing that a
// role the plan defines runs, which the workflow core decides on the check states, so its move
// waits for the read of the head: the row reads GitHub once and applies the answer rather than
// finishing on a task the record does not name.
func TestATestingHeadReadOfAPlanTestingStepReadsWhereNoTaskHoldsTheBranch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		branch   string
		branched bool
	}{
		{branch: "a branch of an earlier run", branched: true},
		{branch: "the issue's branch two started tasks hold", branched: false},
	} {
		t.Run(tc.branch, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newReadRig(t, mergingTestingCapture(tc.branched), func(int32) pullAnswer { return cleanPull })
			var standing phase.Phase
			var task string
			if err := store.TransactWith(ctx, rig.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				pr, err := records.PullRequestRowByNumber(ctx, tx, "acme/widgets", 86)
				if err != nil || pr == nil {
					return fmt.Errorf("read pull request 86: %v (recorded %t)", err, pr != nil)
				}
				task = pr.Task
				standing, _, _, _, _, err = workflow.StandingOfPullRequest(ctx, records, tx, *pr)
				return err
			}); err != nil {
				t.Fatalf("read the task of pull request 86 and where it stands: %v", err)
			}
			if task != "" {
				t.Fatalf("the record names pull request 86 as task %q's, want no task: the case's own premise", task)
			}
			if standing != phase.Step {
				t.Fatalf("pull request 86's task stands in %s, want step from task b's checker step: the case's own premise", standing)
			}

			payload := record.TestingHeadRead{TestingWait: record.TestingWait{Task: "b", Entry: 1, CompletedAt: captureHeadUpdated.Add(time.Minute),
				Record: "test-CAPTURE-1", Serial: 3, Tested: headReadTested, Repo: "acme/widgets", Number: 86}}
			if err := rig.runner.testingHeadRead(ctx, record.OutboxRow{ID: 1, Issue: "CAPTURE-1"}, payload); err != nil {
				t.Fatalf("run the testing head read of task b: %v", err)
			}
			if skipped := rig.lines(t, headReadSkipped); len(skipped) != 0 {
				t.Fatalf("the row finished without a read, why %q, want a read: the workflow waits on task b's testing step", fmt.Sprint(skipped[0]["why"]))
			}
			if got := rig.reads.Load(); got != 1 {
				t.Fatalf("GitHub was read %d times, want once", got)
			}
			if answered := rig.lines(t, headReadAnswered); len(answered) != 1 || answered[0]["readHead"] != "code" {
				t.Fatalf("the row logged answers %v, want one at head code", answered)
			}
		})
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

// The fact the wait-bound runner applies marks its row's event processed under the outbox source
// (record.TestingWaitBoundEventID), so that a retry of the row applies its bound no second time,
// while the row stays queued until the outbox finishes it.
func TestTheRunnersBoundFactMarksItsRowProcessedAndLeavesItQueued(t *testing.T) {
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
}
