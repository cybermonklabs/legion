package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// closeReadLeftIssue is the issue these tests read the checks of, as waitingIssue holds it.
const closeReadLeftIssue = "LEGION-208"

// closeReadLeftMerge is the merge commit of the snapshot closeReadLeftRig.merged stores, which the
// board's check after the merge is compared with.
const closeReadLeftMerge = "4444444444444444444444444444444444444444"

// closeReadLeftStart is where the clock of each of these tests that moves its clock begins.
var closeReadLeftStart = time.Date(2026, 11, 25, 8, 1, 0, 0, time.UTC)

// closeReadLeftTimeout is the failure of a results read of key that the Dispatch client's timeout
// cut short.
func closeReadLeftTimeout(key string) error {
	return fmt.Errorf("call Dispatch GET /api/v1/issues/%s/results: context deadline exceeded", key)
}

// closeReadLeftHold holds every outbox row but a read of an issue's checks (outbox.hold): the rows a
// leave or a judge queues beside the reads need a supervisor, trees and an Envoy publisher that
// these runners do not have.
func closeReadLeftHold(row record.OutboxRow) bool { return row.Kind != record.OutboxKindCloseRead }

// closeReadLeftClock is a clock that its test moves.
type closeReadLeftClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *closeReadLeftClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// set moves the clock to at.
func (c *closeReadLeftClock) set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = at
}

// closeReadLeftRig is the real outbox runner and workflow engine over a record of their own, both
// on clock, the engine lingering a root's tree for an hour after it leaves. The runner reads
// Dispatch through a closeReadBoard whose one check after the merge has no result, so a read that
// answers leaves the close of an issue in verifying waiting, and it runs the reads of checks alone
// (closeReadLeftHold), logging to logs. The board counts each results read it is asked (reads) and
// runs duringRead, where set, at the start of each. entered is when each issue the rig seeds
// entered verifying: a minute before the clock first read.
type closeReadLeftRig struct {
	t          *testing.T
	ctx        context.Context
	pool       *store.Pool
	records    record.Store
	entered    time.Time
	board      *closeReadBoard
	engine     *workflow.Engine
	runner     *outbox
	logs       *syncBuffer
	reads      atomic.Int64
	duringRead func()
}

func newCloseReadLeftRig(t *testing.T, clock func() time.Time) *closeReadLeftRig {
	t.Helper()
	r := &closeReadLeftRig{t: t, ctx: t.Context(), pool: isolatedOutboxPool(t), records: record.NewStore(),
		entered: clock().Add(-time.Minute).UTC().Truncate(time.Microsecond), logs: &syncBuffer{}}
	r.board = &closeReadBoard{outboxDispatch: &outboxDispatch{},
		results: dispatch.IssueResults{Issue: closeReadLeftIssue, Checks: []dispatch.CheckBlock{{BlockID: "c-after", When: dispatch.CheckAfterMerge,
			ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: closeReadLeftMerge}},
			PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult}}}},
		onResults: func() {
			r.reads.Add(1)
			if r.duringRead != nil {
				r.duringRead()
			}
		}}
	r.engine = workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour, Clock: clock}, quietLogger(), workflowtest.Core)
	r.runner = &outbox{dispatchProject: "LEGION", pool: r.pool, records: r.records, dispatch: r.board,
		handlers: []intake.Handler{r.engine}, now: clock, log: jsonLogger(r.logs), hold: closeReadLeftHold,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: clock}
	return r
}

// waiting is waitingIssue keyed key, the root of a tree of its own, in verifying since the rig's
// entered.
func (r *closeReadLeftRig) waiting(key string) record.Issue {
	r.t.Helper()
	issue := waitingIssue(r.t, r.entered, record.StoredWait{Entered: r.entered})
	issue.Key, issue.Tree = key, key
	return issue
}

// seed puts issue standing at its phase (putOutboxIssue): a seed again of an issue moves it there.
func (r *closeReadLeftRig) seed(issue record.Issue) {
	r.t.Helper()
	putOutboxIssue(r.t, r.pool, r.records, issue)
}

// merged stores key's complete merge snapshot at closeReadLeftMerge, the merge the board's check is
// compared with, so a read of key's checks that answers counts for its close.
func (r *closeReadLeftRig) merged(key string) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.PutMergeSnapshot(ctx, tx, key, record.Merge{Number: 42, Head: "1111111111111111111111111111111111111111",
			SHA: closeReadLeftMerge, Base: "main", Repo: "acme/widgets", MergedAt: r.entered})
		return err
	}); err != nil {
		r.t.Fatalf("store the merge snapshot of %s: %v", key, err)
	}
}

// queue enqueues a read of key's checks due at at and answers its row's id.
func (r *closeReadLeftRig) queue(key string, at time.Time) int64 {
	r.t.Helper()
	row := mustOutboxRow(r.t, key, record.CloseRead{Generation: 3}, at)
	var id int64
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = r.records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		r.t.Fatalf("queue a read of the checks of %s: %v", key, err)
	}
	return id
}

// set writes row id's failed attempts and next due time, as a read that kept failing leaves them.
func (r *closeReadLeftRig) set(id int64, attempts int, nextAt time.Time) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, "update outbox set attempts = $2, next_at = $3 where id = $1", id, attempts, nextAt); err != nil {
		r.t.Fatalf("set outbox row %d to %d attempts due %s: %v", id, attempts, nextAt, err)
	}
}

// run drains the rows due at the rig's clock (outbox.RunOnce).
func (r *closeReadLeftRig) run() {
	r.t.Helper()
	if err := r.runner.RunOnce(r.ctx); err != nil {
		r.t.Fatalf("run the outbox: %v", err)
	}
}

// apply applies fact through the rig's engine as eventID, and fails the test where the apply fails
// or is refused.
func (r *closeReadLeftRig) apply(eventID string, fact intake.Fact) {
	r.t.Helper()
	result, err := intake.ApplyFact(r.ctx, r.pool, "test", eventID, fact, r.engine)
	if err != nil || result.Refusal != nil {
		r.t.Fatalf("apply %s = %+v, %v", eventID, result, err)
	}
}

// backlog is a person's move of key to backlog, which takes it out of the workflow.
func (r *closeReadLeftRig) backlog(key string) {
	r.t.Helper()
	r.apply("backlog-"+key, intake.DispatchIssue{Key: key, Seq: 2, Type: "issue.updated", Status: "backlog", Title: "Workflow",
		Rank: "U", ResolvedRepo: "acme/widgets"})
}

// readRows is the id of each read of key's checks the outbox holds, oldest first.
func (r *closeReadLeftRig) readRows(key string) []int64 {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, "select id from outbox where issue = $1 and kind = $2 order by id", key, string(record.OutboxKindCloseRead))
	if err != nil {
		r.t.Fatalf("read the close_read rows of %s: %v", key, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		r.t.Fatalf("read the close_read rows of %s: %v", key, err)
	}
	return ids
}

// logged is each line the runner logged whose message is msg and whose issue is key.
func (r *closeReadLeftRig) logged(msg, key string) []map[string]any {
	r.t.Helper()
	return slices.DeleteFunc(loggedMessages(r.t, r.logs.String(), msg), func(line map[string]any) bool { return line["issue"] != key })
}

// A read of an issue's checks whose issue leaves the workflow while a runner holds the row makes
// no read after the one in flight. The leave drops no row a runner has claimed, under a live lease
// or past it (closeReadLeases, workflow's dropUnreadRows), so the executor asks again, once its
// failed read's fact has committed, whether anything reads the issue's checks. Nothing reads them
// at done, so the row finishes with one line rather than retrying. The rig runs on the wall clock
// because the runner writes its lease on the database's clock.
func TestTheCloseReadARunnerHoldsWhenItsIssueLeavesEndsWithThatAttempt(t *testing.T) {
	t.Parallel()
	for _, lease := range closeReadLeases {
		t.Run(lease.name, func(t *testing.T) {
			t.Parallel()
			r := newCloseReadLeftRig(t, time.Now)
			r.seed(r.waiting(closeReadLeftIssue))
			id := r.queue(closeReadLeftIssue, time.Now())
			r.board.resultsErr = closeReadLeftTimeout(closeReadLeftIssue)
			r.duringRead = func() {
				if lease.lapse {
					if _, err := r.pool.Exec(r.ctx, "update outbox set lease_until = now() - interval '1 second' where id = $1", id); err != nil {
						t.Errorf("lapse the lease of row %d: %v", id, err)
						return
					}
				}
				r.backlog(closeReadLeftIssue)
				if rows := r.readRows(closeReadLeftIssue); !slices.Equal(rows, []int64{id}) {
					t.Errorf("the close_read rows once the issue left during the read = %v, want row %d still standing: the leave drops no row a runner has claimed", rows, id)
				}
			}
			r.run()

			if rows := r.readRows(closeReadLeftIssue); len(rows) != 0 {
				t.Fatalf("the close_read rows after the failed read = %s; want none: nothing reads the checks of an issue out of the workflow", r.describe(rows))
			}
			if reads := r.reads.Load(); reads != 1 {
				t.Fatalf("Dispatch was asked the results %d times, want once: the read in flight when the issue left", reads)
			}
			if lines := r.logged("outbox close read finishes after its failed read: nothing reads its issue's checks now", closeReadLeftIssue); len(lines) != 1 {
				t.Fatalf("logged %v, want one line saying the row finished after its failed read:\n%s", lines, r.logs.String())
			}
			// The rig runs no admission, which writes the record's status after the engine's leave, so
			// the leave shows in the record's phase.
			if issue := recordOf(t, r.pool, r.records, closeReadLeftIssue); issue.Phase != phase.Done || record.InWorkflow(issue) {
				t.Fatalf("the issue stands at %s, %s; want done, out of the workflow: the person's move took it out", issue.Phase, issue.Status)
			}
		})
	}
}

// An issue that leaves the workflow and comes back reads its checks on a fresh row. The leave drops
// the read that waits to run, which had failed for an hour, so the event that asks for a read
// after the return queues a row with no attempts, due now: its first failure waits a second, and
// its answer is the one the close waits on. A row kept across the leave would carry its hour of
// failures into the issue's new run.
func TestAnIssueBackInTheWorkflowReadsOnAFreshRowAfterItsLeave(t *testing.T) {
	t.Parallel()
	clock := &closeReadLeftClock{now: closeReadLeftStart}
	r := newCloseReadLeftRig(t, clock.Now)
	r.seed(r.waiting(closeReadLeftIssue))
	failing := r.queue(closeReadLeftIssue, clock.Now())
	r.set(failing, 12, clock.Now().Add(time.Hour))

	r.backlog(closeReadLeftIssue)
	// Not fatal: a row the leave keeps is the row the return's event would make due again, with its
	// attempts, which the check of that event below names.
	if rows := r.readRows(closeReadLeftIssue); len(rows) != 0 {
		t.Errorf("the close_read rows after the leave = %v, want none: nothing reads the checks of an issue out of the workflow", rows)
	}

	clock.set(clock.Now().Add(time.Minute))
	back := waitingIssue(t, r.entered, record.StoredWait{Entered: r.entered, EnteredGeneration: 4})
	back.Key, back.Tree, back.Generation = closeReadLeftIssue, closeReadLeftIssue, 4
	r.seed(back)
	r.merged(closeReadLeftIssue)
	r.apply("result-after-return", intake.DispatchResultChanged{Key: closeReadLeftIssue, Seq: 3, ResultID: "r1", Check: "c-after", Verdict: "pass"})
	rows := r.readRows(closeReadLeftIssue)
	if len(rows) != 1 {
		t.Fatalf("the close_read rows after the return's event = %v, want one", rows)
	}
	fresh := rowStateOf(t, r.pool, rows[0])
	if rows[0] == failing || fresh.attempts != 0 || !fresh.nextAt.Equal(clock.Now()) {
		t.Fatalf("the read the return's event asked for = row %d at %d attempts, due %s; want a row other than the failed row %d, with no attempts, due now %s",
			rows[0], fresh.attempts, fresh.nextAt, failing, clock.Now())
	}

	r.board.resultsErr = closeReadLeftTimeout(closeReadLeftIssue)
	r.run()
	failed := rowStateOf(t, r.pool, rows[0])
	if want := clock.Now().Add(time.Second); failed.attempts != 1 || !failed.nextAt.Equal(want) {
		t.Fatalf("the fresh row after its failed read = %d attempts, due %s; want 1 attempt, due %s", failed.attempts, failed.nextAt, want)
	}

	r.board.resultsErr = nil
	clock.set(failed.nextAt)
	r.run()
	if left, reads := r.readRows(closeReadLeftIssue), r.reads.Load(); len(left) != 0 || reads != 2 {
		t.Fatalf("after the read answered, close_read rows = %v and Dispatch was asked the results %d times; want no row and two reads", left, reads)
	}
	var wait record.StoredWait
	if err := json.Unmarshal(recordOf(t, r.pool, r.records, closeReadLeftIssue).CloseWait, &wait); err != nil {
		t.Fatalf("decode the stored wait: %v", err)
	}
	if len(wait.Checks) != 1 || wait.Checks[0].ID != "c-after" {
		t.Fatalf("the stored wait = %+v, want it waiting on c-after, as the answered read found it", wait)
	}
}

// A read of an issue's checks that keeps failing is made again a second after its first failure,
// then twice as long after each failure, up to an hour, where it stays: each read costs Dispatch
// its listing of the issue's results on GitHub, and a route that fails for hours would spend that
// every minute for nothing.
func TestAFailingCloseReadBacksOffToAnHour(t *testing.T) {
	t.Parallel()
	clock := &closeReadLeftClock{now: closeReadLeftStart}
	r := newCloseReadLeftRig(t, clock.Now)
	r.seed(r.waiting(closeReadLeftIssue))
	r.board.resultsErr = closeReadLeftTimeout(closeReadLeftIssue)
	id := r.queue(closeReadLeftIssue, clock.Now())
	var want []time.Duration
	for _, seconds := range []int{1, 2, 4, 8, 16, 32, 64, 128, 256, 512, 1024, 2048, 3600, 3600} {
		want = append(want, time.Duration(seconds)*time.Second)
	}

	got := make([]time.Duration, 0, len(want))
	for range want {
		ran := clock.Now()
		r.run()
		state := rowStateOf(t, r.pool, id)
		if state.attempts != len(got)+1 {
			t.Fatalf("after run %d the row holds %d attempts, want %d: each run fails the read once", len(got)+1, state.attempts, len(got)+1)
		}
		got = append(got, state.nextAt.Sub(ran))
		clock.set(state.nextAt)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the waits after each failed read = %v, want %v", got, want)
	}
	if reads := r.reads.Load(); reads != int64(len(want)) {
		t.Fatalf("Dispatch was asked the results %d times, want %d: one read each run", reads, len(want))
	}
}

// An event that changes what a close waits for makes its read at once, though the read has failed
// for an hour and its row waits an hour: the hour is the row's due time, which the event moves to
// now. The events are a result recorded on the issue, a person's first version of the issue's
// Verification document, whose lack failed each read or whose read failed at its check of a passed
// head, and a person's approval of that document after reads that failed on Dispatch's
// results route. A failed read stores no answer, so a version or an approval is taken as one of the
// Verification document by the document the failed read learned from Dispatch's results, or by
// the one the answered read it replaced named.
func TestAnEventMakesAReadBackedOffForAnHourRunNow(t *testing.T) {
	t.Parallel()
	const verification = "verification-208"
	const task = "t"
	blocks := map[int][]dispatch.DocumentBlock{1: {{ID: "c-after", Type: "check", Attributes: map[string]string{"when": "after_merge"}, Text: "The change answers."}}}
	// backedOff seeds the issue merged in verifying, runs one read that answers where answered,
	// then fails a read at its 13th attempt, whose row then waits an hour, and answers that row.
	backedOff := func(t *testing.T, r *closeReadLeftRig, clock *closeReadLeftClock, answered bool, fail func()) int64 {
		t.Helper()
		r.seed(r.waiting(closeReadLeftIssue))
		r.merged(closeReadLeftIssue)
		if answered {
			first := r.queue(closeReadLeftIssue, clock.Now())
			r.run()
			if slices.Contains(r.readRows(closeReadLeftIssue), first) {
				t.Fatalf("the first read's row %d stands, want it finished on its answer", first)
			}
		}
		id := r.queue(closeReadLeftIssue, clock.Now())
		r.set(id, 12, clock.Now())
		fail()
		r.run()
		if state := rowStateOf(t, r.pool, id); state.attempts != 13 || !state.nextAt.Equal(clock.Now().Add(time.Hour)) {
			t.Fatalf("the failed row = %d attempts, due %s; want 13 attempts, due an hour after now %s", state.attempts, state.nextAt, clock.Now())
		}
		return id
	}
	for _, tc := range []struct {
		name     string
		answered bool
		// fail sets the board so the read fails, answer so the read answers, and event is what
		// happened in Dispatch once the read could answer.
		fail, answer func(r *closeReadLeftRig)
		event        intake.Fact
	}{
		{
			name:   "a result recorded on the issue",
			fail:   func(r *closeReadLeftRig) { r.board.resultsErr = closeReadLeftTimeout(closeReadLeftIssue) },
			answer: func(r *closeReadLeftRig) { r.board.resultsErr = nil },
			event:  intake.DispatchResultChanged{Key: closeReadLeftIssue, Seq: 3, ResultID: "r1", Check: "c-after", Verdict: "pass"},
		},
		{
			name: "a first version of the Verification document",
			fail: func(r *closeReadLeftRig) {
				r.board.results.VerificationArtifactID = verification
				r.board.approval = dispatch.Approval{LatestVersion: 0}
			},
			answer: func(r *closeReadLeftRig) {
				r.board.approval, r.board.blocks = dispatch.Approval{LatestVersion: 1}, blocks
			},
			event: intake.DispatchArtifact{Key: closeReadLeftIssue, ArtifactID: verification, Kind: intake.DispatchArtifactVersion, Version: 1,
				Mark: record.EventMark{Seq: 3}},
		},
		{
			name: "a first version of the Verification document after the read failed at its check of a passed head",
			fail: func(r *closeReadLeftRig) {
				r.board.results.VerificationArtifactID = verification
				// Dispatch can serve the first version before its event reaches the daemon.
				r.board.approval, r.board.blocks = dispatch.Approval{LatestVersion: 1}, blocks
				issue := recordOf(r.t, r.pool, r.records, closeReadLeftIssue)
				if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
					version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "plan-artifact",
						Source: record.PlanSourceOwner, GivenAt: r.entered}
					tasks := []record.PlanTask{{Issue: issue.Key, Generation: issue.Generation, Task: task, PlanVersion: 1,
						BlockText: "Task t.", State: record.TaskWaiting}}
					if err := r.records.PutPlan(ctx, tx, version, tasks, nil); err != nil {
						return err
					}
					return r.records.SetPassedHead(ctx, tx, issue.Key, issue.Generation, task, "2222222222222222222222222222222222222222")
				}); err != nil {
					r.t.Fatalf("store the plan and passed head of %s: %v", issue.Key, err)
				}
			},
			answer: func(r *closeReadLeftRig) {
				issue := recordOf(r.t, r.pool, r.records, closeReadLeftIssue)
				if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
					return r.records.SetPassedHead(ctx, tx, issue.Key, issue.Generation, task, issue.Merge.Head)
				}); err != nil {
					r.t.Fatalf("record the pass at the merged head of %s: %v", issue.Key, err)
				}
			},
			event: intake.DispatchArtifact{Key: closeReadLeftIssue, ArtifactID: verification, Kind: intake.DispatchArtifactVersion, Version: 1,
				Mark: record.EventMark{Seq: 3}},
		},
		{
			name:     "an approval of the Verification document after its results route failed",
			answered: true,
			fail:     func(r *closeReadLeftRig) { r.board.resultsErr = closeReadLeftTimeout(closeReadLeftIssue) },
			answer:   func(r *closeReadLeftRig) { r.board.resultsErr, r.board.approved = nil, 1 },
			event: intake.DispatchArtifact{Key: closeReadLeftIssue, ArtifactID: verification, Kind: intake.DispatchArtifactApproved, Version: 1,
				Actor: dispatch.Actor{Kind: "user", ID: "alice"}, Mark: record.EventMark{Seq: 3}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clock := &closeReadLeftClock{now: closeReadLeftStart}
			r := newCloseReadLeftRig(t, clock.Now)
			if tc.answered {
				r.board.results.VerificationArtifactID = verification
				r.board.approval, r.board.blocks = dispatch.Approval{LatestVersion: 1}, blocks
			}
			backedOff(t, r, clock, tc.answered, func() { tc.fail(r) })

			tc.answer(r)
			before := r.reads.Load()
			r.apply("event", tc.event)
			r.run()
			if reads, rows := r.reads.Load()-before, r.readRows(closeReadLeftIssue); reads != 1 || len(rows) != 0 {
				t.Fatalf("after the event Dispatch was asked the results %d times and close_read rows = %v; want one read, now, and no row left", reads, rows)
			}
		})
	}
}

// A read of the checks of an issue that nothing will read them for ends before any call, and its
// row finishes with the end line's outcome unused: an issue a person's park left at done on its
// open change with no open production check, and an issue in the workflow short of verifying with
// no change, whose close no judge reads yet. An open production check reads the issue's newest read
// at its next look, so the same read at done with such a check is made.
func TestACloseReadOfAnIssueNothingReadsEndsWithoutACall(t *testing.T) {
	t.Parallel()
	parked := func(r *closeReadLeftRig) record.Issue {
		issue := r.waiting(closeReadLeftIssue)
		issue.Phase, issue.Status, issue.NextChange, issue.NextChanges = phase.Done, "backlog", 3, 1
		issue.CloseWaitSince, issue.CloseWait = nil, nil
		return issue
	}
	implementing := func(r *closeReadLeftRig) record.Issue {
		issue := r.waiting(closeReadLeftIssue)
		issue.Phase, issue.Status = phase.Implementing, "in_progress"
		issue.CloseWaitSince, issue.CloseWait = nil, nil
		return issue
	}
	read := func(t *testing.T, issueOf func(*closeReadLeftRig) record.Issue, openCheckToo bool) *closeReadLeftRig {
		t.Helper()
		clock := &closeReadLeftClock{now: closeReadLeftStart}
		r := newCloseReadLeftRig(t, clock.Now)
		issue := issueOf(r)
		r.seed(issue)
		if openCheckToo {
			putProductionCheck(t, r.pool, r.records, openCheck(issue, "a1b2c3d4"))
		}
		r.queue(closeReadLeftIssue, clock.Now())
		r.run()
		return r
	}
	unused := func(r *closeReadLeftRig) []map[string]any {
		return slices.DeleteFunc(r.logged("outbox close read ended", closeReadLeftIssue), func(line map[string]any) bool { return line["outcome"] != "unused" })
	}

	t.Run("a. at done with no open check", func(t *testing.T) {
		t.Parallel()
		r := read(t, parked, false)
		if reads, rows, lines := r.reads.Load(), r.readRows(closeReadLeftIssue), unused(r); reads != 0 || len(rows) != 0 || len(lines) != 1 {
			t.Fatalf("Dispatch was asked the results %d times, close_read rows = %v, unused end lines = %v; want no read, the row finished and one line\n%s",
				reads, rows, lines, r.logs.String())
		}
	})
	t.Run("b. at done with an open production check", func(t *testing.T) {
		t.Parallel()
		r := read(t, parked, true)
		if reads, lines := r.reads.Load(), unused(r); reads != 1 || len(lines) != 0 {
			t.Fatalf("Dispatch was asked the results %d times, unused end lines = %v; want one read: the check's next look reads it\n%s",
				reads, lines, r.logs.String())
		}
	})
	t.Run("c. in the workflow with no judge", func(t *testing.T) {
		t.Parallel()
		r := read(t, implementing, false)
		if reads, rows, lines := r.reads.Load(), r.readRows(closeReadLeftIssue), unused(r); reads != 0 || len(rows) != 0 || len(lines) != 1 {
			t.Fatalf("Dispatch was asked the results %d times, close_read rows = %v, unused end lines = %v; want no read, the row finished and one line\n%s",
				reads, rows, lines, r.logs.String())
		}
	})
}

// A read of an issue's checks that answers makes due now each read of the project whose run of
// failures began after the previous read that answered: the route such a read failed on may answer
// again, and the read would otherwise wait out its backoff of up to an hour. A read whose failures
// began before that previous answer kept failing while other reads answered, as one issue's route
// can, and keeps its own due time. Each read made due is logged, naming its issue. The clock steps
// ten seconds at a time, and at each step only the row the step names is due.
func TestAnAnsweredCloseReadMakesDueTheReadsThatBeganFailingSinceThePreviousAnswer(t *testing.T) {
	t.Parallel()
	const a, b, c = closeReadLeftIssue, "LEGION-209", "LEGION-210"
	const swept = "outbox close read answered; a read that began failing since the previous answer is made due"
	clock := &closeReadLeftClock{now: closeReadLeftStart}
	r := newCloseReadLeftRig(t, clock.Now)
	for _, key := range []string{a, b, c} {
		r.seed(r.waiting(key))
	}
	r.merged(a)
	r.board.resultsErrFor = map[string]error{b: closeReadLeftTimeout(b), c: closeReadLeftTimeout(c)}
	at := func(step int) time.Time { return closeReadLeftStart.Add(time.Duration(step) * 10 * time.Second) }
	readC, readA, readB := r.queue(c, at(0)), r.queue(a, at(1)), r.queue(b, at(3))

	// t0: C's read fails. Its row is moved an hour out, so only the sweep makes it due at t1.
	r.run()
	if state := rowStateOf(t, r.pool, readC); state.attempts != 1 {
		t.Fatalf("at t0 C's row holds %d attempts, want its one failed read", state.attempts)
	}
	r.set(readC, 1, at(0).Add(time.Hour))

	// t1: A's read answers. No read answered before C's run of failures began.
	clock.set(at(1))
	r.run()
	if slices.Contains(r.readRows(a), readA) {
		t.Fatalf("at t1 A's row %d stands, want it finished on its answer", readA)
	}
	if state := rowStateOf(t, r.pool, readC); !state.nextAt.Equal(at(1)) {
		t.Fatalf("at t1 C's row is due %s, want %s: no read answered since C began failing at t0", state.nextAt, at(1))
	}
	if lines := r.logged(swept, c); len(lines) != 1 {
		t.Fatalf("at t1 the lines naming C made due = %v, want one\n%s", lines, r.logs.String())
	}

	// t2: C's read fails again. Its run of failures still began at t0, before A's answer at t1.
	clock.set(at(2))
	r.run()
	if state := rowStateOf(t, r.pool, readC); state.attempts != 2 {
		t.Fatalf("at t2 C's row holds %d attempts, want its second failed read", state.attempts)
	}
	r.set(readC, 12, at(2).Add(time.Hour))

	// t3: B's read fails, its run of failures beginning after A's answer at t1.
	clock.set(at(3))
	r.run()
	if state := rowStateOf(t, r.pool, readB); state.attempts != 1 {
		t.Fatalf("at t3 B's row holds %d attempts, want its one failed read", state.attempts)
	}
	r.set(readB, 12, at(3).Add(time.Hour))

	// t4: a fresh read of A answers, the previous answer having come at t1.
	clock.set(at(4))
	again := r.queue(a, at(4))
	r.run()
	if slices.Contains(r.readRows(a), again) {
		t.Fatalf("at t4 A's row %d stands, want it finished on its answer", again)
	}
	if state := rowStateOf(t, r.pool, readB); !state.nextAt.Equal(at(4)) {
		t.Fatalf("at t4 B's row is due %s, want %s: B began failing at t3, after A's answer at t1", state.nextAt, at(4))
	}
	if lines := r.logged(swept, b); len(lines) != 1 {
		t.Fatalf("at t4 the lines naming B made due = %v, want one\n%s", lines, r.logs.String())
	}
	if state := rowStateOf(t, r.pool, readC); !state.nextAt.Equal(at(2).Add(time.Hour)) {
		t.Fatalf("at t4 C's row is due %s, want %s: C began failing at t0, before A's answer at t1", state.nextAt, at(2).Add(time.Hour))
	}
	if lines := r.logged(swept, c); len(lines) != 1 {
		t.Fatalf("by t4 the lines naming C made due = %v, want only t1's\n%s", lines, r.logs.String())
	}
}

// A read of an issue's checks that fails after another read of the project answered during its
// attempt retries on the short backoff, 64 s after a 13th failure, rather than its climb to the
// hour, where that answer would have made it due: the sweep chose it, its run of failures having
// begun after the answer before, and could not move it with its attempt in flight; or the attempt
// is the first failure the outbox remembers of it. The retry is logged, naming its issue. A read
// whose run of failures began before the previous answer kept failing while other reads answered,
// and keeps the hour though another read answers during its attempt. C's read is the only one due
// at each run; the clock steps ten seconds at a time.
func TestACloseReadThatFailsWhileAnotherAnswersRetriesSoon(t *testing.T) {
	t.Parallel()
	const a, c = closeReadLeftIssue, "LEGION-210"
	const soon = "outbox close read failed after another read of the project answered; it retries on the short backoff"
	at := func(step int) time.Time { return closeReadLeftStart.Add(time.Duration(step) * 10 * time.Second) }
	for _, tc := range []struct {
		name string
		// before is what happened to C before the run in which A answers during C's attempt, which
		// begins at at(attempt).
		before  func(r *closeReadLeftRig, clock *closeReadLeftClock, readA, readC int64)
		attempt int
		short   bool
	}{
		{
			name:    "a read the answer chose with its attempt in flight",
			attempt: 1,
			short:   true,
			before: func(r *closeReadLeftRig, _ *closeReadLeftClock, _, readC int64) {
				r.run()
				r.set(readC, 12, at(1))
			},
		},
		{
			name:    "a read whose first remembered failure comes after the answer",
			attempt: 0,
			short:   true,
			before:  func(*closeReadLeftRig, *closeReadLeftClock, int64, int64) {},
		},
		{
			name:    "a read whose failures began before the previous answer",
			attempt: 2,
			before: func(r *closeReadLeftRig, clock *closeReadLeftClock, readA, readC int64) {
				r.run()
				r.set(readC, 1, at(0).Add(time.Hour))
				clock.set(at(1))
				if err := r.runner.closeRead(r.ctx, record.OutboxRow{ID: readA, Kind: record.OutboxKindCloseRead, Issue: closeReadLeftIssue}); err != nil {
					r.t.Fatalf("A's read at t1 = %v, want it answered", err)
				}
				r.set(readC, 12, at(2))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clock := &closeReadLeftClock{now: closeReadLeftStart}
			r := newCloseReadLeftRig(t, clock.Now)
			for _, key := range []string{a, c} {
				r.seed(r.waiting(key))
			}
			r.merged(a)
			r.board.resultsErrFor = map[string]error{c: closeReadLeftTimeout(c)}
			readA := r.queue(a, closeReadLeftStart.Add(24*time.Hour))
			readC := r.queue(c, closeReadLeftStart)
			r.set(readC, 12, closeReadLeftStart)
			tc.before(r, clock, readA, readC)

			// A's read answers ten seconds into C's attempt.
			clock.set(at(tc.attempt))
			answeredAt := at(tc.attempt).Add(10 * time.Second)
			var answered bool
			r.duringRead = func() {
				if answered {
					return
				}
				answered = true
				clock.set(answeredAt)
				if err := r.runner.closeRead(r.ctx, record.OutboxRow{ID: readA, Kind: record.OutboxKindCloseRead, Issue: a}); err != nil {
					t.Errorf("A's read while C's was in flight = %v, want it answered", err)
				}
			}
			r.run()
			if !answered {
				t.Fatalf("no read of C's results ran at t%d, want C's due read", tc.attempt)
			}
			want, wait, lines := answeredAt.Add(time.Hour), "the hour", 0
			if tc.short {
				want, wait, lines = answeredAt.Add(64*time.Second), "64 s, the short backoff", 1
			}
			if state := rowStateOf(t, r.pool, readC); state.attempts != 13 || !state.nextAt.Equal(want) {
				t.Fatalf("C's row after its read failed while A's answered = %d attempts, due %s; want 13, due %s: %s",
					state.attempts, state.nextAt, want, wait)
			}
			if logged := r.logged(soon, c); len(logged) != lines {
				t.Fatalf("the lines naming C's short retry = %v, want %d\n%s", logged, lines, r.logs.String())
			}
		})
	}
}

// A read the sweep chose with its attempt in flight retries soon however its failure falls against
// the sweep's transaction: the choice is noted as the sweep makes it, so a failure that lands
// before the sweep's update commits still finds it. A read the sweep chose whose attempt began after
// the answer failed on a route that still fails, and keeps its hour.
func TestASweptReadFailingBeforeTheSweepCommitsRetriesSoon(t *testing.T) {
	t.Parallel()
	var streaks closeReadStreaks
	inFlight := record.OutboxRow{ID: 7, Kind: record.OutboxKindCloseRead, Issue: "LEGION-210"}
	after := record.OutboxRow{ID: 8, Kind: record.OutboxKindCloseRead, Issue: "LEGION-211"}
	t0 := closeReadLeftStart
	streaks.failed(inFlight, t0)
	streaks.failed(after, t0)
	began := t0.Add(10 * time.Second)
	due := streaks.answered(1, t0.Add(20*time.Second))
	if _, chosen := due[inFlight.ID]; !chosen {
		t.Fatalf("the sweep after the answer chose %v, want row %d, failing since before any answer", due, inFlight.ID)
	}
	if !streaks.failedSoon(inFlight, began, t0.Add(25*time.Second)) {
		t.Fatalf("row %d, chosen with its attempt in flight, failed before the sweep's update committed and keeps its hour; want the short retry", inFlight.ID)
	}
	if streaks.failedSoon(after, t0.Add(30*time.Second), t0.Add(40*time.Second)) {
		t.Fatalf("row %d, chosen and run after the answer, failed and retries soon; want its hour", after.ID)
	}
}
