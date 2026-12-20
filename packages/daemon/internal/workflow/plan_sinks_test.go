package workflow

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The words this file reads are written out, not taken from the record, so the same file runs
// against a daemon before the hold, whose record has no such names, and fails there on what that
// daemon does: the reason a held issue's copy carries (record.HoldPlanSinks), the code its refusal
// of a completion carries (record.PlanSinksHeldCode), the line the hold's beginning logs and the line
// each refused completion logs.
const (
	sinksHoldReason  = "plan-sinks"
	sinksHeldCode    = "PLAN_SINKS_HELD"
	sinksHeldLine    = "workflow: a plan with other than one task that no task needs holds its issue"
	sinksRefusedLine = "workflow: a completion of an issue held for its plan's tasks that no task needs is refused"
)

// lockedLog is a log a test reads back, written by the engine at each commit.
type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// lines is how many lines of the log hold msg.
func (l *lockedLog) lines(msg string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Count(l.buf.String(), msg)
}

// sinksCase is a plan the tests below seed on LEGION-208 at implementing: each task one
// implementer's step of an agent of its own, a done (or passed, on a run of task attestation)
// at it, and b running there with its implementer's run open at entry 1, each with its own pull
// request at head-<task>. With no needs, a and b are two tasks that no task needs; with b needing
// a, b alone is one.
type sinksCase struct {
	pool    func(*testing.T) *pgxpool.Pool
	attests bool
	passed  record.TaskState
	bNeeds  []string
}

// seedSinks seeds tc's plan, and writes the issue's copy at implementing, where the plan's rows
// stood before the release that holds such a plan, so the hold is the load's to write. It answers
// the engine, logging to the answered log, and b's implementer's completion.
func seedSinks(t *testing.T, pool *pgxpool.Pool, tc sinksCase) (*Engine, *lockedLog, record.Issue, intake.HandoffComplete) {
	t.Helper()
	engine := returnEngine()
	logged := &lockedLog{}
	engine.log = slog.New(slog.NewTextHandler(logged, nil))
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: tc.passed, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, needs: tc.bNeeds,
			state: record.TaskRunning, place: stepPlace(1)})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if tc.attests {
			if err := records.MarkRunStarted(t.Context(), tx, root.Key, root.Generation, root.Key, stepClock, true); err != nil {
				return err
			}
		}
		if err := records.DeletePullRequest(t.Context(), tx, root.Repo, 42); err != nil {
			return err
		}
		issue, err := records.Issue(t.Context(), tx, root.Key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s back: %v", root.Key, err)
		}
		return records.PutStanding(t.Context(), tx, *issue, record.PhaseCopy{Phase: phase.Implementing})
	})
	if tc.attests {
		assertAttestationRun(t, pool, root.Key, root.Generation)
	}
	seedTaskPRs(t, pool, root.Key, "a", "b")
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 1},
		agentClaim(t, root.Key, "implementer-2"), record.RunEntry{Entry: 1, Task: "implement b"}, stepClock, true)
	implemented := completedBy(t, root.Key, claim.RoleImplementer, "implementer-2", "b", "")
	implemented.Entry = 1
	return engine, logged, root, implemented
}

// sinksSeen is what the tests below read of key once a fact applied, for a failure's message: where
// it stands, its linger, each task, the starts of the merger and of the implementer's retro, and the
// held notices.
func sinksSeen(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) string {
	t.Helper()
	issue := issueOf(t, pool, engine, key)
	var tasks []string
	for id, task := range tasksOf(t, pool, engine, key) {
		tasks = append(tasks, fmt.Sprintf("%s %s at %+v", id, task.State, task.Place))
	}
	linger := "none"
	if issue.LingerUntil != nil {
		linger = issue.LingerUntil.String()
	}
	return fmt.Sprintf("phase %s, hold %+v, status %s, linger until %s; tasks %v; merger starts %d; held notices %+v",
		issue.Phase, issue.Hold, issue.Status, linger, tasks, len(roleStartsOf(t, pool, key, claim.RoleMerger)),
		noticesOf(t, pool, key, "held"))
}

// A plan with two tasks that no task needs, which intake refuses and a plan stored before intake
// recorded needs gives, holds its issue where its state is loaded, and the workflow core steps none
// of its work. Before the hold, the pass of b's implementation, b's last step, moved b on through
// the core's move past its last step, as no task of such a plan merges: on a run of the earlier
// rule b ended done, and the issue with it, with no merge and no linger; on a run of task
// attestation b ended passed beside a, each waiting for a merge's gate that no task holds, with
// nothing left to move either. Now the completion is refused PLAN_SINKS_HELD, unspent, b stands
// running at its step, the issue is held for the plan from implementing, its architect is told the
// version once, and the log holds one line of the hold's beginning and one line for each refused
// call: the same completion sent three times writes three lines of refusal, one line of the hold
// and one notice, and a boot after them writes no line of either.
//
// Its control, TestAPlanOfOneSinkStillMoves, passes the same completion on a plan whose b needs a.
func TestAPlanOfTwoSinksHoldsItsIssueWhereItsStateIsLoaded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		sinksCase
	}{
		{name: "a run of the earlier rule", sinksCase: sinksCase{pool: migratedPool, passed: record.TaskDone}},
		{name: "a run of task attestation", sinksCase: sinksCase{pool: attestationPool, attests: true, passed: record.TaskPassed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := tc.pool(t)
			engine, logged, root, implemented := seedSinks(t, pool, tc.sinksCase)
			result := complete(t, pool, engine, "b-implemented", implemented)
			for range 2 {
				if again := complete(t, pool, engine, "b-implemented", implemented); again.Refusal == nil || again.Refusal.Code != sinksHeldCode {
					t.Fatalf("b's implementer's completion sent again = %+v (refusal %+v), want refused %s", again, again.Refusal, sinksHeldCode)
				}
			}
			rebooted(t, pool)
			applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})
			seen := sinksSeen(t, pool, engine, root.Key)
			if result.Refusal == nil || result.Refusal.Code != sinksHeldCode || !result.Unspent {
				t.Fatalf("b's implementer's completion = %+v (refusal %+v), want refused %s, unspent; the issue after it: %s",
					result, result.Refusal, sinksHeldCode, seen)
			}
			if !strings.Contains(result.Refusal.Message, "Version 1 of the plan of "+root.Key) || !strings.Contains(result.Refusal.Message, "do not give up") {
				t.Errorf("the refusal says %q, want the plan's version and that the worker does not give up", result.Refusal.Message)
			}
			issue := issueOf(t, pool, engine, root.Key)
			if issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.Reason != sinksHoldReason || issue.Hold.From != phase.Implementing {
				t.Fatalf("%s stands %s, want held from implementing for its plan's tasks that no task needs", root.Key, seen)
			}
			tasks := tasksOf(t, pool, engine, root.Key)
			assertTask(t, tasks, "a", tc.passed, stepPlace(1))
			assertTask(t, tasks, "b", record.TaskRunning, stepPlace(1))
			held := noticesOf(t, pool, root.Key, "held")
			if len(held) != 1 || held[0].Reason != sinksHoldReason || held[0].Phase != phase.Implementing ||
				!strings.Contains(held[0].Summary, "Version 1 of the plan of "+root.Key) || !strings.Contains(held[0].Summary, sinksHeldCode) {
				t.Errorf("the held notices of %s = %+v, want one for the plan's tasks that no task needs, naming version 1 and %s", root.Key, held, sinksHeldCode)
			}
			if refused, began := logged.lines(sinksRefusedLine), logged.lines(sinksHeldLine); refused != 3 || began != 1 {
				t.Errorf("the engine logged %d lines of refusal and %d of the hold's beginning for three refused completions and a boot, want 3 and 1",
					refused, began)
			}
		})
	}
}

// The control of TestAPlanOfTwoSinksHoldsItsIssueWhereItsStateIsLoaded: the same completion on a
// plan whose b needs a, so b alone is needed by no task, is taken, and b, the task that merges,
// moves past its last step to its retro, no hold standing and none told.
func TestAPlanOfOneSinkStillMoves(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, logged, root, implemented := seedSinks(t, pool, sinksCase{pool: migratedPool, passed: record.TaskDone, bNeeds: []string{"a"}})
	mustTake(t, "b's implementer's completion", complete(t, pool, engine, "b-implemented", implemented))
	seen := sinksSeen(t, pool, engine, root.Key)
	if b := tasksOf(t, pool, engine, root.Key)["b"]; b.State != record.TaskRunning || b.Place.Kind != record.PlaceRetro && b.Place.Kind != record.PlaceMerge {
		t.Fatalf("b after its last step's pass is %s at %+v, want running at its retro or its merge; the issue: %s", b.State, b.Place, seen)
	}
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase == phase.Held || len(noticesOf(t, pool, root.Key, "held")) != 0 ||
		logged.lines(sinksHeldLine) != 0 {
		t.Fatalf("the plan of one task that no task needs is held: %s", seen)
	}
}

// The hold cannot deadlock, and its words name a version the plan's rules take. The issue held for
// its plan's tasks that no task needs is refused a completion whose words keep each task as Legion
// stored it, a and b with no needs, and add one task that needs a and b. The version an architect
// would write from the plan's document, in which b needs a, is refused: b is running, and a later
// version can change only its text. The version the words name, a and b kept with no needs and c
// needing a and b, is taken and ends the hold, and b's completion, refused while the hold stood
// and left unspent, is taken when sent again: b is done at its last step, no longer the issue's
// merge, and c, whose needs are then done, starts.
func TestAVersionOfOneSinkEndsTheHoldAndTheRefusedCompletionIsTaken(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _, root, implemented := seedSinks(t, pool, sinksCase{pool: migratedPool, passed: record.TaskDone})
	result := complete(t, pool, engine, "b-implemented", implemented)
	if result.Refusal == nil || result.Refusal.Code != sinksHeldCode {
		t.Fatalf("b's implementer's completion before the version = %+v (refusal %+v), want refused %s; the issue: %s",
			result, result.Refusal, sinksHeldCode, sinksSeen(t, pool, engine, root.Key))
	}
	for _, says := range []string{"a needs no task; b needs no task", "adds one new task that needs a and b"} {
		if !strings.Contains(result.Refusal.Message, says) {
			t.Fatalf("the refusal says %q, want it to name the version that keeps the stored needs: %q", result.Refusal.Message, says)
		}
	}
	apply := applyFacts(t, pool, engine)
	refused := apply("version-2-from-the-document", laterVersion(t, root.Key, root.Generation, 2,
		keyed(t, "a", "", []string{"implementer"}), keyed(t, "b", "", []string{"implementer"}, "a"),
		keyed(t, "c", "", []string{"tester"}, "b")))
	if refused.Refusal == nil || !strings.Contains(refused.Refusal.Message, "task b is running, so a later version can change only its text") {
		t.Fatalf("the version in which b needs a = %+v (refusal %+v), want it refused for b's change", refused, refused.Refusal)
	}
	mustTake(t, "version 2 as the words name it", apply("version-2", laterVersion(t, root.Key, root.Generation, 2,
		keyed(t, "a", "", []string{"implementer"}), keyed(t, "b", "", []string{"implementer"}),
		keyed(t, "c", "", []string{"tester"}, "a", "b"))))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.Hold != nil {
		t.Fatalf("%s after version 2 stands %s, want implementing with no hold", root.Key, sinksSeen(t, pool, engine, root.Key))
	}
	mustTake(t, "b's implementer's completion sent again", complete(t, pool, engine, "b-implemented", implemented))
	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "b", record.TaskDone, stepPlace(1))
	if c := tasks["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) {
		t.Fatalf("c after b's pass is %s at %+v, want running at its first step; the issue: %s", c.State, c.Place, sinksSeen(t, pool, engine, root.Key))
	}
}

// The boot holds each issue whose change has not merged and whose plan has no one task that merges,
// so no load comes first, and logs the beginning of each hold once, which is how the first boot of
// the release counts them: the boot's fact over the plan of
// TestAPlanOfTwoSinksHoldsItsIssueWhereItsStateIsLoaded's earlier rule holds the issue, tells its
// architect once and logs one line; a second boot finds it held and logs nothing.
func TestTheBootHoldsAPlanOfTwoSinks(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, logged, root, _ := seedSinks(t, pool, sinksCase{pool: migratedPool, passed: record.TaskDone})
	rebooted(t, pool)
	applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})
	issue := issueOf(t, pool, engine, root.Key)
	if issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.Reason != sinksHoldReason {
		t.Fatalf("%s after the boot stands %s, want held for its plan's tasks that no task needs", root.Key, sinksSeen(t, pool, engine, root.Key))
	}
	rebooted(t, pool)
	applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 2})
	if held := noticesOf(t, pool, root.Key, "held"); len(held) != 1 {
		t.Errorf("the boots told %s's architect %+v, want one held notice", root.Key, held)
	}
	if n := logged.lines(sinksHeldLine); n != 1 {
		t.Errorf("two boots logged %d lines of the hold's beginning, want 1", n)
	}
}

// The hold of a plan's tasks that no task needs stands only while the issue's merge is still ahead
// (record.MergeAhead). An issue in verifying has merged its change, and a version registered there
// is kept as a request rather than written, so a hold there could not end; an issue at its merge has
// a task the workflow core's line gives that merge. Of a plan of two such tasks, a done and b at its
// merge, running or done with the issue's own state verifying, neither issue is held: the hold
// answers no refusal, the issue stands where its tasks put it, nobody is told and no line is logged.
func TestAnIssuePastItsMergeIsNotHeldForItsPlansSinks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		b    record.TaskState
		own  record.IssueState
		want phase.Phase
	}{
		{name: "at its merge", b: record.TaskRunning, want: phase.Merging},
		{name: "in verifying", b: record.TaskDone, own: record.IssueVerifying, want: phase.Verifying},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, logged := migratedPool(t), returnEngine(), &lockedLog{}
			engine.log = slog.New(slog.NewTextHandler(logged, nil))
			root := stepRoot(t, pool, tc.want)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: tc.b,
					place: record.TaskPlace{Kind: record.PlaceMerge}})
			// No boot pass runs first (factTx, not applyInTx): b at its merge has no merger's run,
			// whose claim the boot's open of uncounted runs would need.
			var held bool
			factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := engine.store.Issue(ctx, tx, root.Key)
				if err != nil || issue == nil {
					return fmt.Errorf("read %s: %v", root.Key, err)
				}
				issue.OwnState = tc.own
				if _, err := engine.writeIssue(ctx, tx, *issue); err != nil {
					return err
				}
				if issue, err = engine.store.Issue(ctx, tx, root.Key); err != nil {
					return err
				}
				_, held, err = engine.HoldForSinks(ctx, tx, *issue)
				return err
			})
			// Read as the store holds it, with no boot pass either (issueOf runs one).
			var stands record.Issue
			seedRecord(t, pool, func(tx pgx.Tx) error {
				issue, err := record.NewStore().Issue(t.Context(), tx, root.Key)
				if err != nil || issue == nil {
					return fmt.Errorf("read %s: %v", root.Key, err)
				}
				stands = *issue
				return nil
			})
			seen := fmt.Sprintf("phase %s, hold %+v, held notices %+v", stands.Phase, stands.Hold, noticesOf(t, pool, root.Key, "held"))
			if held {
				t.Fatalf("%s %s is held for its plan's tasks that no task needs: %s", root.Key, tc.name, seen)
			}
			if stands.Phase != tc.want || stands.Hold != nil {
				t.Fatalf("%s %s stands %s, want %s with no hold", root.Key, tc.name, seen, tc.want)
			}
			if len(noticesOf(t, pool, root.Key, "held")) != 0 || logged.lines(sinksHeldLine) != 0 {
				t.Fatalf("%s %s was told or logged a hold: %s", root.Key, tc.name, seen)
			}
		})
	}
}

// The merge of the one task at its merge moves its issue on, on a plan of two tasks that no task
// needs: a done, and b at its merge with its merger's run open. GitHub's merge of b's own pull
// request is the issue's merge (record.StoredPlan.MergingTask takes b, the one such task at its
// merge, a being done), so the issue leaves merging for verifying or done, unheld. Before, no task
// of such a plan merged, so the merge of b's pull request was no merge of the issue and the issue
// stood at merging with nothing left to move it.
func TestTheMergeOfTheOneTaskAtItsMergeMovesItsIssueOn(t *testing.T) {
	t.Parallel()
	pool, engine := migratedPool(t), returnEngine()
	root := stepRoot(t, pool, phase.Merging)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskRunning,
			place: record.TaskPlace{Kind: record.PlaceMerge}})
	seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().DeletePullRequest(t.Context(), tx, root.Repo, 42) })
	seedTaskPRs(t, pool, root.Key, "a", "b")
	merger := seedReleasedAgent(t, pool, root.Key, claim.RoleMerger, claim.NumberedAgentName(claim.RoleMerger, claim.FirstAgentNumber))
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "b", Kind: record.PlaceMerge}, merger,
		record.RunEntry{Entry: 1, Task: "Merge the pull request."}, stepClock, true)
	mustSpend(t, "the merge of b's pull request", applyFacts(t, pool, engine)("merged-b",
		intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 45, MergeSHA: "merge-b", HeadSHA: "head-b"}))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Verifying && issue.Phase != phase.Done || issue.Hold != nil {
		t.Fatalf("%s after the merge of b's pull request stands %s, want verifying or done, unheld", root.Key, sinksSeen(t, pool, engine, root.Key))
	}
}
