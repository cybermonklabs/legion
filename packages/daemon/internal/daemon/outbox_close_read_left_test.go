package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const closeReadLeftIssue = "LEGION-208"

const closeReadLeftMerge = "4444444444444444444444444444444444444444"

var closeReadLeftStart = time.Date(2026, 11, 25, 8, 1, 0, 0, time.UTC)

func closeReadLeftTimeout(key string) error {
	return fmt.Errorf("call Dispatch GET /api/v1/issues/%s/results: context deadline exceeded", key)
}

func closeReadLeftHold(row record.OutboxRow) bool { return row.Kind != record.OutboxKindCloseRead }

type closeReadLeftClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *closeReadLeftClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *closeReadLeftClock) set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = at
}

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

func (r *closeReadLeftRig) waiting(key string) record.Issue {
	r.t.Helper()
	issue := waitingIssue(r.t, r.entered, record.StoredWait{Entered: r.entered})
	issue.Key, issue.Tree = key, key
	return issue
}

func (r *closeReadLeftRig) seed(issue record.Issue) {
	r.t.Helper()
	putOutboxIssue(r.t, r.pool, r.records, issue)
}

func (r *closeReadLeftRig) merged(key string) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.PutMergeSnapshot(ctx, tx, key, record.Merge{Number: 42, Head: "1111111111111111111111111111111111111111", HeadConfirmed: true,
			SHA: closeReadLeftMerge, Base: "main", Repo: "acme/widgets", MergedAt: r.entered})
		return err
	}); err != nil {
		r.t.Fatalf("store the merge snapshot of %s: %v", key, err)
	}
}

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

func (r *closeReadLeftRig) set(id int64, attempts int, nextAt time.Time) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, "update outbox set attempts = $2, next_at = $3 where id = $1", id, attempts, nextAt); err != nil {
		r.t.Fatalf("set outbox row %d to %d attempts due %s: %v", id, attempts, nextAt, err)
	}
}

func (r *closeReadLeftRig) run() {
	r.t.Helper()
	if err := r.runner.RunOnce(r.ctx); err != nil {
		r.t.Fatalf("run the outbox: %v", err)
	}
}

func (r *closeReadLeftRig) apply(eventID string, fact intake.Fact) {
	r.t.Helper()
	result, err := intake.ApplyFact(r.ctx, r.pool, "test", eventID, fact, r.engine)
	if err != nil || result.Refusal != nil {
		r.t.Fatalf("apply %s = %+v, %v", eventID, result, err)
	}
}

func (r *closeReadLeftRig) backlog(key string) {
	r.t.Helper()
	r.apply("backlog-"+key, intake.DispatchIssue{Key: key, Seq: 2, Type: "issue.updated", Status: "backlog", Title: "Workflow",
		Rank: "U", ResolvedRepo: "acme/widgets"})
}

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

func (r *closeReadLeftRig) logged(msg, key string) []map[string]any {
	r.t.Helper()
	return slices.DeleteFunc(loggedMessages(r.t, r.logs.String(), msg), func(line map[string]any) bool { return line["issue"] != key })
}

func TestTheCloseReadARunnerHoldsWhenItsIssueLeavesEndsWithThatAttempt(t *testing.T) {
	t.Parallel()
	r := newCloseReadLeftRig(t, time.Now)
	r.seed(r.waiting(closeReadLeftIssue))
	id := r.queue(closeReadLeftIssue, time.Now())
	r.board.resultsErr = closeReadLeftTimeout(closeReadLeftIssue)
	r.duringRead = func() {
		r.backlog(closeReadLeftIssue)
		if rows := r.readRows(closeReadLeftIssue); !slices.Equal(rows, []int64{id}) {
			t.Errorf("the close_read rows once the issue left during the read = %v, want row %d still standing: the leave drops no row a runner holds", rows, id)
		}
	}
	r.run()

	if rows := r.readRows(closeReadLeftIssue); len(rows) != 0 {
		t.Fatalf("the close_read rows after the failed read = %v, row %d at %d attempts; want none: nothing reads the checks of an issue out of the workflow",
			rows, rows[0], rowStateOf(t, r.pool, rows[0]).attempts)
	}
	if reads := r.reads.Load(); reads != 1 {
		t.Fatalf("Dispatch was asked the results %d times, want once: the read in flight when the issue left", reads)
	}
	if lines := r.logged("outbox close read finishes after its failed read: nothing reads its issue's checks now", closeReadLeftIssue); len(lines) != 1 {
		t.Fatalf("logged %v, want one line saying the row finished after its failed read:\n%s", lines, r.logs.String())
	}
	if issue := recordOf(t, r.pool, r.records, closeReadLeftIssue); issue.Phase != phase.Done || record.InWorkflow(issue) {
		t.Fatalf("the issue stands at %s, %s; want done, out of the workflow: the person's move took it out", issue.Phase, issue.Status)
	}
}

func TestAnIssueBackInTheWorkflowReadsOnAFreshRowAfterItsLeave(t *testing.T) {
	t.Parallel()
	clock := &closeReadLeftClock{now: closeReadLeftStart}
	r := newCloseReadLeftRig(t, clock.Now)
	r.seed(r.waiting(closeReadLeftIssue))
	failing := r.queue(closeReadLeftIssue, clock.Now())
	r.set(failing, 12, clock.Now().Add(time.Hour))

	r.backlog(closeReadLeftIssue)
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

func TestAnEventMakesAReadBackedOffForAnHourRunNow(t *testing.T) {
	t.Parallel()
	const verification = "verification-208"
	const task = "t"
	blocks := map[int][]dispatch.DocumentBlock{1: {{ID: "c-after", Type: "check", Attributes: map[string]string{"when": "after_merge"}, Text: "The change answers."}}}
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
		name         string
		answered     bool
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
				r.runner.tokens = roleTokens{}
				r.runner.githubAPI = githubtest.Server(r.t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
					if req.URL.Path != "/repos/acme/widgets/git/ref/heads/main" {
						githubtest.Unexpected(r.t, w, req)
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"object": map[string]string{"sha": closeReadLeftMerge}})
				}})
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

	r.run()
	if state := rowStateOf(t, r.pool, readC); state.attempts != 1 {
		t.Fatalf("at t0 C's row holds %d attempts, want its one failed read", state.attempts)
	}
	r.set(readC, 1, at(0).Add(time.Hour))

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

	clock.set(at(2))
	r.run()
	if state := rowStateOf(t, r.pool, readC); state.attempts != 2 {
		t.Fatalf("at t2 C's row holds %d attempts, want its second failed read", state.attempts)
	}
	r.set(readC, 12, at(2).Add(time.Hour))

	clock.set(at(3))
	r.run()
	if state := rowStateOf(t, r.pool, readB); state.attempts != 1 {
		t.Fatalf("at t3 B's row holds %d attempts, want its one failed read", state.attempts)
	}
	r.set(readB, 12, at(3).Add(time.Hour))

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

func TestACloseReadThatFailsWhileAnotherAnswersRetriesSoon(t *testing.T) {
	t.Parallel()
	const a, c = closeReadLeftIssue, "LEGION-210"
	const soon = "outbox close read failed after another read of the project answered; it retries on the short backoff"
	at := func(step int) time.Time { return closeReadLeftStart.Add(time.Duration(step) * 10 * time.Second) }
	for _, tc := range []struct {
		name    string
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
