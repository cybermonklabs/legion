package daemon

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// startLeftLine is the line the outbox writes when the machine refuses to bring a claim back for a
// start whose work the issue has left (supervise.ErrStartLeft).
const startLeftLine = "outbox start serves a phase or a run the issue left before its claim was brought back; finished without acting"

// startLeftBound is the real time each wait of the test is given: the outbox's run of the row,
// which hands the claim's machine its request and waits for its decision, and the machine's own
// waits (Machine.Wait, Machine.Claim, which waits for the decision in flight). Each ends in well
// under a second against the test's database, so one that has not ended in this much real time is
// a machine that hung: the test fails there, naming what it waited for, rather than holding the
// test binary to its deadline.
const startLeftBound = 30 * time.Second

// startLeftWithin runs wait on a goroutine of its own and answers what it returned, failing t if
// it has not returned within startLeftBound, or what is left of the binary's deadline less a second
// where that is sooner (testwait.Bounded).
func startLeftWithin[T any](t *testing.T, what string, wait func() T) T {
	t.Helper()
	done := make(chan T, 1)
	go func() { done <- wait() }()
	return testwait.ReceiveWithin(t, testwait.Bounded(t, startLeftBound, time.Second), what, "the claim's machine has not ended its decision", done)
}

// The outbox judges a start on its own read of the issue, which the workflow's move of the issue
// does not wait on, and the machine judges the start's phase and run again under its own lock
// (supervise.StartWork). Here the move commits after the outbox's read and before the machine's
// judge: the judge, wired as the daemon wires it, first moves the issue from implementing to
// testing and then answers as the daemon does, so the machine answers supervise.ErrStartLeft to
// the spawn of a queued claim, the resume by rule of a claim the daemon suspended, and the retry
// of a failed or a retired claim alike. Each start row then ends once, with the outbox's one line
// saying so: the row is not kept to run again, no error is kept on it and no "outbox row failed"
// line is written, no refused retry is recorded (retryRefused, whose cyber-policy branch would
// write its own line), no process starts, and the claim is left as it was. The negative control is
// an outbox that hands the machine's refusal back to the row: it keeps the row with the error, to
// run again at its backoff, and a failed or retired claim's refusal goes through retryRefused.
func TestAStartRowWhoseClaimTheMachineFindsLeftEndsOnceWithoutARetry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		claim supervise.Claim
	}{
		{"a spawn of a queued claim", supervise.Claim{State: supervise.StateQueued}},
		{"a resume by rule of a claim the daemon suspended", supervise.Claim{State: supervise.StateSuspended, Generation: 1,
			Session: "ses-implementer", SessionFile: "/tmp/implementer.jsonl", SuspendedBy: supervise.SuspendedByDaemon}},
		{"a retry of a failed claim", supervise.Claim{State: supervise.StateFailed, Generation: 1,
			Session: "ses-implementer", SessionFile: "/tmp/implementer.jsonl",
			Failure: "launch failures ran out", FailureCause: supervise.CauseNeverRegistered, FailedAt: time.Now().UTC()}},
		{"a retry of a retired claim", supervise.Claim{State: supervise.StateRetired, Generation: 1,
			Session: "ses-implementer", SessionFile: "/tmp/implementer.jsonl"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
			putOutboxIssue(t, pool, records, issue)
			openTree(t, pool, "LEGION", issue.Tree)
			holdSlot(t, pool, issue.Key)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())

			// The judge as the daemon wires it, whose first call commits the issue's move to testing
			// before it answers: the move lands after the outbox's read and before the machine's own.
			daemonHolds := (&workflowRuntime{pool: pool, records: records}).phaseHolds
			var mu sync.Mutex
			var judged []supervise.Delivery
			sup.deps.PhaseHolds = func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
				mu.Lock()
				first := len(judged) == 0
				judged = append(judged, d)
				mu.Unlock()
				if first {
					moved := issue
					moved.Phase = phase.Testing
					if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
						return records.PutIssue(ctx, tx, moved)
					}); err != nil {
						return false, err
					}
				}
				return daemonHolds(ctx, c, d)
			}

			token := mustClaimToken(t, issue.Key, claim.RoleImplementer)
			before := tc.claim
			before.Token, before.Project, before.Tree, before.Issue, before.Role = token, "legion", issue.Tree, issue.Key, claim.RoleImplementer
			machine, _, err := sup.Create(ctx, before, "")
			if err != nil {
				t.Fatalf("create the implementer claim %s: %v", before.State, err)
			}

			var logged testlog.Buffer
			runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records,
				supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: time.Now,
				provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
				},
				remove: func(context.Context, workspace.Workspace, sync.Locker) error { return nil },
			}
			enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree,
				Role: claim.RoleImplementer, Generation: issue.Generation, Phase: issue.Phase, Task: "Implement LEGION-208."}, time.Now()))

			if err := startLeftWithin(t, "the outbox's run of the start row", func() error { return runner.RunOnce(ctx) }); err != nil {
				t.Fatalf("run the start row: %v", err)
			}
			startLeftWithin(t, "the end of the implementer machine's decisions", func() struct{} {
				machine.Wait()
				return struct{}{}
			})

			mu.Lock()
			asked := append([]supervise.Delivery(nil), judged...)
			mu.Unlock()
			if len(asked) == 0 || asked[0].Phase != phase.Implementing || asked[0].Generation != issue.Generation {
				t.Fatalf("the machine judged %+v, want the start judged first for implementing on run %d", asked, issue.Generation)
			}
			kept, attempts, lastError := superviseRowsOf(t, pool, issue.Key)
			lines := logged.String()
			if kept != 0 || strings.Count(lines, startLeftLine) != 1 || strings.Contains(lines, "outbox row failed") ||
				strings.Contains(lines, "cyber_policy") {
				t.Fatalf("the start row the machine refused left %d start rows (attempts %d, last error %q), wrote the finish line %d times and a failure line %t; "+
					"want the row ended once with its line, kept for no retry and recorded as no refused retry. Log:\n%s",
					kept, attempts, lastError, strings.Count(lines, startLeftLine), strings.Contains(lines, "outbox row failed"), lines)
			}
			if started := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")); started != 0 {
				t.Fatalf("the runtime started %d processes for a start the issue left, want none", started)
			}
			got := startLeftWithin(t, "the implementer's claim, read through its machine's lock", machine.Claim)
			if got.State != before.State || got.SuspendedBy != before.SuspendedBy || got.Failure != before.Failure || got.Session != before.Session {
				t.Fatalf("the claim after the refused start = %s by %q, failure %q, session %q; want it as it was: %s by %q, failure %q, session %q",
					got.State, got.SuspendedBy, got.Failure, got.Session, before.State, before.SuspendedBy, before.Failure, before.Session)
			}
		})
	}
}

// phaseLeftLine is the line the outbox writes when its own read finds a start is not the work of
// the place its issue stands at (record.Issue.HoldsStart).
const phaseLeftLine = "outbox start serves a phase the issue has left; finished without acting"

// A start row names the plan task whose step it starts (record.SuperviseRequest.PlanTask), and the
// outbox's own read and the machine's judge both judge it by that task's own standing
// (record.Issue.HoldsStart; supervise.StartWork.PlanTask, which the daemon's phaseHolds answers):
// with task a held or stopped at its merge beside task b at its merge, LEGION-208 standing in
// merging, the outbox finishes a start of a's merge without acting, and spawns the merger for a
// start of b's. Where the move that holds b commits after the outbox's read and before the
// machine's judge, the machine is asked of b's start by its plan task and answers
// supervise.ErrStartLeft: the row ends once with the outbox's line and no process starts.
//
// The faults it catches are a read that judges a named start on the issue's standing (its control:
// record.PhaseHolds at 7dbe43ec, under which the start of stopped a's merge spawns the merger) and a
// start whose plan task the machine is not handed (its control: the outbox's StartWork at
// 7dbe43ec, with no PlanTask, under which the judge is asked of b's start with no task, answers on
// the issue's standing and the merger spawns).
func TestAStartRowOfAHeldOrStoppedTasksMergeIsJudgedByItsPlanTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// a is task a's state at its merge; task is the plan task the start names; holdsB is the
		// judge's first call holding task b before it answers.
		a      record.TaskState
		task   string
		holdsB bool
		spawns bool
		line   string
	}{
		{"a start of a's merge, a held beside b's", record.TaskHeld, "a", false, false, phaseLeftLine},
		{"a start of a's merge, a stopped beside b's", record.TaskStopped, "a", false, false, phaseLeftLine},
		{"a start of b's merge, a stopped beside it", record.TaskStopped, "b", false, true, ""},
		{"a start of b's merge, b held after the outbox's read", record.TaskRunning, "b", true, false, startLeftLine},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Merging, Generation: 1, Status: "in_progress"}
			putOutboxIssue(t, pool, records, issue)
			openTree(t, pool, "LEGION", issue.Tree)
			holdSlot(t, pool, issue.Key)
			atMerge := record.TaskPlace{Kind: record.PlaceMerge}
			seedPlanTasks(t, pool, records, issue,
				planTaskSeed{id: "a", state: tc.a, place: atMerge, steps: []string{"implementer"}},
				planTaskSeed{id: "b", state: record.TaskRunning, place: atMerge, steps: []string{"implementer"}})
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			daemonHolds := (&workflowRuntime{pool: pool, records: records}).phaseHolds
			var mu sync.Mutex
			var judged []supervise.Delivery
			sup.deps.PhaseHolds = func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
				mu.Lock()
				first := len(judged) == 0
				judged = append(judged, d)
				mu.Unlock()
				if first && tc.holdsB {
					if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
						return records.HoldTask(ctx, tx, issue.Key, issue.Generation, "b", "")
					}); err != nil {
						return false, err
					}
				}
				return daemonHolds(ctx, c, d)
			}
			token := mustClaimToken(t, issue.Key, claim.RoleMerger)
			machine, _, err := sup.Create(ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
				Role: claim.RoleMerger, State: supervise.StateQueued}, "")
			if err != nil {
				t.Fatalf("create the merger claim: %v", err)
			}
			var logged testlog.Buffer
			runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records,
				supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: time.Now,
				provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
				},
				remove: func(context.Context, workspace.Workspace, sync.Locker) error { return nil },
			}
			enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree,
				Role: claim.RoleMerger, Generation: issue.Generation, Phase: phase.Merging, PlanTask: tc.task,
				Task: "Merge task " + tc.task + "'s pull request."}, time.Now()))

			if err := startLeftWithin(t, "the outbox's run of the start row", func() error { return runner.RunOnce(ctx) }); err != nil {
				t.Fatalf("run the start row: %v", err)
			}
			startLeftWithin(t, "the end of the merger machine's decisions", func() struct{} {
				machine.Wait()
				return struct{}{}
			})

			mu.Lock()
			asked := append([]supervise.Delivery(nil), judged...)
			mu.Unlock()
			if tc.holdsB && (len(asked) == 0 || asked[0].PlanTask != tc.task) {
				t.Fatalf("the machine judged %+v, want the start judged first for its plan task %q", asked, tc.task)
			}
			started := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume"))
			if tc.spawns {
				if started != 1 {
					t.Fatalf("the runtime started %d processes for the start of b's merge, want one. Log:\n%s", started, logged.String())
				}
				return
			}
			if lines := logged.String(); started != 0 || strings.Count(lines, tc.line) != 1 {
				t.Fatalf("the start of task %s's merge started %d processes and wrote %q %d times, want none and once. Log:\n%s",
					tc.task, started, tc.line, strings.Count(lines, tc.line), lines)
			}
		})
	}
}

// superviseRowsOf is how many supervise rows of issue the outbox still holds, and the attempts and
// last error of the newest one where it holds any.
func superviseRowsOf(t *testing.T, pool *store.Pool, issue string) (int, int, string) {
	t.Helper()
	ctx := context.Background()
	var kept int
	if err := pool.QueryRow(ctx, "select count(*) from outbox where issue = $1 and kind = $2", issue, string(record.OutboxKindSupervise)).Scan(&kept); err != nil {
		t.Fatalf("count the supervise rows of %s: %v", issue, err)
	}
	if kept == 0 {
		return 0, 0, ""
	}
	var attempts int
	var lastError *string
	if err := pool.QueryRow(ctx, "select attempts, last_error from outbox where issue = $1 and kind = $2 order by id desc limit 1",
		issue, string(record.OutboxKindSupervise)).Scan(&attempts, &lastError); err != nil {
		t.Fatalf("read the supervise row of %s: %v", issue, err)
	}
	if lastError == nil {
		return kept, attempts, ""
	}
	return kept, attempts, *lastError
}
