package workflow

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const (
	sinksHoldReason   = "plan-sinks"
	sinksHeldCode     = "PLAN_SINKS_HELD"
	sinksHeldLine     = "workflow: this release holds an issue whose plan of two or more tasks records no needs"
	sinksRefusedLine  = "workflow: a completion of an issue held for its plan's unrecorded needs is refused"
	sinksVersionWords = "registers a new version of the plan (register_plan)"
)

type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) lines(msg string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Count(l.buf.String(), msg)
}

type sinksCase struct {
	pool    func(*testing.T) *pgxpool.Pool
	attests bool
	passed  record.TaskState
	bNeeds  []string
}

func seedSinks(t *testing.T, pool *pgxpool.Pool, tc sinksCase) (*Engine, *lockedLog, record.Issue, intake.HandoffComplete) {
	t.Helper()
	engine := returnEngine()
	logged := &lockedLog{}
	engine.log = slog.New(slog.NewTextHandler(logged, nil))
	root := stepRoot(t, pool, phase.Implementing)
	needs := tc.bNeeds
	if tc.attests {
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().MarkRunStarted(t.Context(), tx, root.Key, root.Generation, root.Key, stepClock, true)
		})
		if len(needs) == 0 {
			needs = []string{"a"}
		}
	}
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: tc.passed, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, needs: needs,
			state: record.TaskRunning, place: stepPlace(1)})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if tc.attests && len(tc.bNeeds) == 0 {
			if err := forgetFixtureNeeds(t.Context(), tx, root, "b"); err != nil {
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

func forgetFixtureNeeds(ctx context.Context, tx pgx.Tx, root record.Issue, task string) error {
	tag, err := tx.Exec(ctx, `update plan_tasks set needs = '{}' where issue = $1 and generation = $2 and task = $3
		and cardinality(needs) > 0`, root.Key, root.Generation, task)
	if err == nil && tag.RowsAffected() != 1 {
		return fmt.Errorf("lost the needs of %d rows for task %s of %s, want 1", tag.RowsAffected(), task, root.Key)
	}
	return err
}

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

func TestAVersionOfOneSinkEndsTheHoldAndTheRefusedCompletionIsTaken(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _, root, implemented := seedSinks(t, pool, sinksCase{pool: migratedPool, passed: record.TaskDone})
	result := complete(t, pool, engine, "b-implemented", implemented)
	if result.Refusal == nil || result.Refusal.Code != sinksHeldCode {
		t.Fatalf("b's implementer's completion before the version = %+v (refusal %+v), want refused %s; the issue: %s",
			result, result.Refusal, sinksHeldCode, sinksSeen(t, pool, engine, root.Key))
	}
	for _, says := range []string{"holds 2 tasks (a, b) and records no needs for any of them",
		"keeps every task of version 1 with its steps and no needs", "adds one new task that needs a and b"} {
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

func TestBootKeepsTheMergeHeldWhenNoTaskOwnsIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _, root, _ := seedSinks(t, pool, sinksCase{passed: record.TaskDone})
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		b := storedTaskID(t, tx, engine.store, root.Key, root.Generation, "b")
		if err := engine.store.MoveTask(ctx, tx, b, stepPlace(1), record.TaskDone); err != nil {
			return err
		}
		return engine.WriteIssue(ctx, tx, root)
	})
	before := storedIssue(t, pool, root.Key)
	if before.Phase != phase.Held || before.Hold == nil || before.Hold.From != phase.Merging {
		t.Fatalf("premise: phase %s and hold %+v, want held from merging", before.Phase, before.Hold)
	}

	rebooted(t, pool)
	applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})

	after := storedIssue(t, pool, root.Key)
	if after.Phase != phase.Held || after.Hold == nil || after.Hold.From != phase.Merging || after.Hold.Reason != sinksHoldReason {
		t.Fatalf("after boot: phase %s and hold %+v, want the plan's merge still held", after.Phase, after.Hold)
	}
}

func TestTheWriteThatFirstDerivesTheHoldBeginsIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, logged, root, _ := seedSinks(t, pool, sinksCase{pool: migratedPool, passed: record.TaskDone})
	for range 2 {
		factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			issue, err := engine.store.Issue(ctx, tx, root.Key)
			if err != nil || issue == nil {
				return fmt.Errorf("read %s: %v", root.Key, err)
			}
			return engine.WriteIssue(ctx, tx, *issue)
		})
	}
	stands := issueOf(t, pool, engine, root.Key)
	if stands.Phase != phase.Held || stands.Hold == nil || stands.Hold.Reason != sinksHoldReason {
		t.Fatalf("%s after two writes stands %s, want held for its plan's tasks that no task needs", root.Key, sinksSeen(t, pool, engine, root.Key))
	}
	if held := noticesOf(t, pool, root.Key, "held"); len(held) != 1 || held[0].Reason != sinksHoldReason {
		t.Errorf("two writes told %s's architect %+v, want one held notice of its plan's tasks that no task needs", root.Key, held)
	}
	if n := logged.lines(sinksHeldLine); n != 1 {
		t.Errorf("two writes logged %d lines of the hold's beginning, want 1", n)
	}
}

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

type mergeShape struct {
	attests bool
	tasks   []planTask
}

func seedMergeShape(t *testing.T, shape mergeShape) (*pgxpool.Pool, *Engine, record.Issue, map[string]claim.Token) {
	t.Helper()
	pool := migratedPool(t)
	if shape.attests {
		pool = attestationPool(t)
	}
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Merging)
	if shape.attests {
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().MarkRunStarted(t.Context(), tx, root.Key, root.Generation, root.Key, stepClock, true)
		})
	}
	seedTasks(t, pool, root.Key, root.Generation, shape.tasks...)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if shape.attests {
			if err := forgetFixtureNeeds(t.Context(), tx, root, "b"); err != nil {
				return err
			}
		}
		return records.DeletePullRequest(t.Context(), tx, root.Repo, 42)
	})
	ids := make([]string, len(shape.tasks))
	for i, task := range shape.tasks {
		ids[i] = task.id
	}
	seedTaskPRs(t, pool, root.Key, ids...)
	mergers := map[string]claim.Token{}
	for i, task := range shape.tasks {
		if task.place.Kind != record.PlaceMerge || task.state != record.TaskRunning {
			continue
		}
		mergers[task.id] = seedReleasedAgent(t, pool, root.Key, claim.RoleMerger, claim.NumberedAgentName(claim.RoleMerger, claim.FirstAgentNumber+i))
		seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: task.id, Kind: record.PlaceMerge}, mergers[task.id],
			record.RunEntry{Entry: 1, Task: "Merge the pull request."}, stepClock, true)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(t.Context(), tx, root.Key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s back: %v", root.Key, err)
		}
		return records.PutStanding(t.Context(), tx, *issue, record.PhaseCopy{Phase: phase.Merging})
	})
	rebooted(t, pool)
	applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})
	return pool, engine, root, mergers
}

func atMerge(id string, state record.TaskState, needs ...string) planTask {
	return planTask{id: id, steps: []string{"implementer"}, agents: []claim.Agent{claim.Agent("implementer-" + id)}, needs: needs,
		state: state, place: record.TaskPlace{Kind: record.PlaceMerge}}
}

func atStep(id string, state record.TaskState) planTask {
	return planTask{id: id, steps: []string{"implementer"}, agents: []claim.Agent{claim.Agent("implementer-" + id)}, state: state, place: stepPlace(1)}
}

func heldForSinks(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, when string, from phase.Phase) {
	t.Helper()
	seen := sinksSeen(t, pool, engine, key)
	issue := issueOf(t, pool, engine, key)
	if issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.Reason != sinksHoldReason || from != "" && issue.Hold.From != from {
		t.Fatalf("%s %s stands %s, want held for its plan's tasks that no task needs (from %q)", key, when, seen, from)
	}
	if held := noticesOf(t, pool, key, "held"); len(held) != 1 || held[0].Reason != sinksHoldReason {
		t.Fatalf("%s %s: the held notices = %+v, want the one of its plan's tasks that no task needs", key, when, held)
	}
	if starts := roleStartsOf(t, pool, key, claim.RoleMerger); len(starts) != 0 {
		t.Fatalf("%s %s: the merger started %d times, want never while the plan gives no one task the merge: %s", key, when, len(starts), seen)
	}
}

func TestTwoTasksThatNoTaskNeedsAtTheirMergesStartNoMerger(t *testing.T) {
	t.Parallel()
	pool, engine, root, _ := seedMergeShape(t, mergeShape{tasks: []planTask{atMerge("a", record.TaskRunning), atMerge("b", record.TaskRunning)}})
	heldForSinks(t, pool, engine, root.Key, "after the boot", phase.Merging)
}

func TestOneTaskAtItsMergeWhileAnotherHasWorkStartsNoMerger(t *testing.T) {
	t.Parallel()
	pool, engine, root, _ := seedMergeShape(t, mergeShape{attests: true, tasks: []planTask{atStep("a", record.TaskPassed), atMerge("b", record.TaskRunning, "a")}})
	heldForSinks(t, pool, engine, root.Key, "after the boot", phase.Merging)
}

func TestAPersonsMergeOfAHeldTasksPullRequestMovesThatTaskOn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		shape mergeShape
	}{
		{name: "two at their merges", shape: mergeShape{tasks: []planTask{atMerge("a", record.TaskRunning), atMerge("b", record.TaskRunning)}}},
		{name: "one at its merge while another has passed its steps", shape: mergeShape{attests: true,
			tasks: []planTask{atStep("a", record.TaskPassed), atMerge("b", record.TaskRunning, "a")}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, root, _ := seedMergeShape(t, tc.shape)
			logged := &lockedLog{}
			engine.log = slog.New(slog.NewTextHandler(logged, nil))
			mustSpend(t, "the person's merge of b's pull request", applyFacts(t, pool, engine)("merged-b",
				intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 45, MergeSHA: "merge-b", HeadSHA: "head-b"}))
			if took, held := logged.lines("moves that task alone on"), logged.lines("pullRequest=sjawhar/legion#45 phase=held"); took != 1 || held != 1 {
				t.Errorf("the merge of b logged %d takes, %d of them with the issue held, want 1 and 1", took, held)
			}
			if n := logged.lines(sinksHeldLine); n != 0 {
				t.Errorf("the merge of b logged %d lines of a hold's beginning, want none: the hold began at the boot", n)
			}
			assertTask(t, tasksOf(t, pool, engine, root.Key), "b", record.TaskDone, record.TaskPlace{Kind: record.PlaceMerge})
			for _, run := range openRunsNow(t, pool, root.Key) {
				if run.Ref.Task().String() == "b" {
					t.Fatalf("b's run %+v is open after its merge, want it ended", run)
				}
			}
			heldForSinks(t, pool, engine, root.Key, "after the person's merge of b", phase.Merging)
		})
	}
}

func TestAHeldTasksMergeOpensTheStackedCheckWaitingOnItsBranch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		shape mergeShape
	}{
		{name: "the issue is held", shape: mergeShape{tasks: []planTask{atMerge("a", record.TaskRunning), atMerge("b", record.TaskRunning)}}},
		{name: "the issue is not held", shape: mergeShape{tasks: []planTask{atStep("a", record.TaskDone), atMerge("b", record.TaskRunning, "a")}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, root, _ := seedMergeShape(t, tc.shape)
			const child = "LEGION-209"
			merged := stepClock.Add(-time.Hour)
			branch := taskBranch(t, pool, root.Key, "b")
			seedAt(t, pool, record.Issue{Key: child, Repo: root.Repo, DefaultBranch: "main", GitHubRepo: root.Repo,
				Project: root.Project, Tree: child, Title: "stacked", Phase: phase.Done, Generation: 1,
				Status: record.DoneStatus}, phase.Done)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				if err := records.PutPullRequest(t.Context(), tx, record.PullRequest{State: record.PullRequestMerged, Issue: child,
					Repo: root.Repo, Number: 60, Branch: "legion/" + child, Base: branch, HeadSHA: "head-child", MergeSHA: "merge-child",
					MergedAt: merged, MergedIntoIssueBase: true, Failing: []string{}}); err != nil {
					return err
				}
				return records.SetStackedCheckWait(t.Context(), tx, child, "legion/"+child, branch, merged)
			})
			assertStackedWait(t, pool, child, branch, merged)
			mustSpend(t, "the merge of b's pull request", applyFacts(t, pool, engine)("merged-b",
				intake.PullRequestMerged{Repo: root.Repo, Number: 45, MergeSHA: "merge-b", HeadSHA: "head-b", Base: "main",
					MergedAt: merged.Add(time.Minute)}))
			assertStackedWait(t, pool, child, "", time.Time{})
			if check := productionCheck(t, pool, child); check == nil || !check.Open() || check.Number != 45 || check.MergeSHA != "merge-b" {
				t.Fatalf("%s's production check after the merge of b = %+v, want it open on %s#45 at merge-b", child, check, root.Repo)
			}
		})
	}
}

func TestATodoOnARootHeldForItsPlansTasksKeepsTheHold(t *testing.T) {
	t.Parallel()
	pool, engine, root, _ := seedMergeShape(t, mergeShape{tasks: []planTask{atMerge("a", record.TaskRunning), atMerge("b", record.TaskRunning)}})
	heldForSinks(t, pool, engine, root.Key, "after the boot", phase.Merging)
	started := startsWritten(t, pool, root.Key)
	mustSpend(t, "the person's todo on the held root", applyFacts(t, pool, engine)("todo",
		intake.DispatchIssue{Key: root.Key, ResolvedRepo: root.Repo, Seq: 5, Type: "issue.updated", Status: "todo",
			Title: root.Title, Rank: "U", HandedOver: true}))
	heldForSinks(t, pool, engine, root.Key, "after the person's todo", phase.Merging)
	if now := startsWritten(t, pool, root.Key); now != started {
		t.Fatalf("%s had %d step starts before the todo and %d after it, want none added: the hold starts nothing (%s)",
			root.Key, started, now, sinksSeen(t, pool, engine, root.Key))
	}
	writes := statusWrites(t, pool, root.Key)
	if len(writes) == 0 {
		t.Fatalf("%s queued no status write for the todo, want the record's status back over it", root.Key)
	}
	wrote := writes[len(writes)-1]
	if wrote.ObservedStatus != "todo" || !strings.Contains(wrote.Reason, sinksVersionWords) {
		t.Fatalf("the todo's status write = %+v, want it keyed on the todo with the words that name the version", wrote)
	}
}

func TestARetryOfAHeldTaskOfAPlanOfTwoSinksNamesTheVersionThatEndsTheHold(t *testing.T) {
	t.Parallel()
	pool, engine, root, _ := seedMergeShape(t, mergeShape{tasks: []planTask{atStep("a", record.TaskStopped), atMerge("b", record.TaskRunning)}})
	heldForSinks(t, pool, engine, root.Key, "after the boot", "")
	started := startsWritten(t, pool, root.Key)
	result := applyFacts(t, pool, engine)("retry", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Reason: "go on"})
	if result.Refusal == nil || result.Refusal.Code != sinksHeldCode || !strings.Contains(result.Refusal.Message, sinksVersionWords) {
		t.Fatalf("the architect's retry of %s = %+v, want it refused %s with the words that name the version that ends the hold",
			root.Key, result.Refusal, sinksHeldCode)
	}
	heldForSinks(t, pool, engine, root.Key, "after the refused retry", "")
	if now := startsWritten(t, pool, root.Key); now != started {
		t.Fatalf("%s had %d step starts before the refused retry and %d after it, want none added (%s)",
			root.Key, started, now, sinksSeen(t, pool, engine, root.Key))
	}
}

func TestAnOperatorRestartOfARoleOfAPlanOfTwoSinksAnswersTheHold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		shape mergeShape
		role  claim.Role
		held  bool
	}{
		{name: "a role that runs no step of the held issue", role: claim.RoleImplementer, held: true,
			shape: mergeShape{tasks: []planTask{atMerge("a", record.TaskRunning), atMerge("b", record.TaskRunning)}}},
		{name: "a role that runs a step of the held issue", role: claim.RoleMerger, held: true,
			shape: mergeShape{tasks: []planTask{atMerge("a", record.TaskRunning), atMerge("b", record.TaskRunning)}}},
		{name: "control: the same role of a one-sink plan", role: claim.RoleImplementer,
			shape: mergeShape{tasks: []planTask{atStep("a", record.TaskDone), atMerge("b", record.TaskRunning, "a")}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, root, _ := seedMergeShape(t, tc.shape)
			if tc.held {
				heldForSinks(t, pool, engine, root.Key, "after the boot", phase.Merging)
			}
			started := startsWritten(t, pool, root.Key)
			result := applyFacts(t, pool, engine)("restart", intake.RestartPhase{Issue: root.Key, Role: tc.role})
			refusedForSinks := result.Refusal != nil && result.Refusal.Code == sinksHeldCode
			switch {
			case tc.held && (!refusedForSinks || !strings.Contains(result.Refusal.Message, sinksVersionWords)):
				t.Fatalf("the operator's restart of the %s of %s = %+v, want it refused %s with the words that name the version that ends the hold",
					tc.role, root.Key, result.Refusal, sinksHeldCode)
			case !tc.held && refusedForSinks:
				t.Fatalf("the operator's restart of the %s of the one-sink %s was refused %+v, want no answer of the hold", tc.role, root.Key, result.Refusal)
			}
			if tc.held {
				heldForSinks(t, pool, engine, root.Key, "after the refused restart", phase.Merging)
				if now := startsWritten(t, pool, root.Key); now != started {
					t.Fatalf("%s had %d step starts before the refused restart and %d after it, want none added (%s)",
						root.Key, started, now, sinksSeen(t, pool, engine, root.Key))
				}
			}
		})
	}
}

func TestAStartOfAHeldIssueWaitsForTheVersionThatEndsTheHold(t *testing.T) {
	t.Parallel()
	joined := func(root record.Issue, needs ...string) intake.TaskJoined {
		return intake.TaskJoined{Issue: root.Key, Generation: root.Generation, Task: "d", Branch: "legion/" + root.Key + ".d", Needs: needs, Attempt: 1}
	}
	t.Run("held", func(t *testing.T) {
		t.Parallel()
		pool, engine, root, apply := waitingSteps(t)
		seedRecord(t, pool, func(tx pgx.Tx) error {
			tag, err := tx.Exec(t.Context(), `update plan_tasks set needs = '{}' where issue = $1 and generation = $2 and cardinality(needs) > 0`,
				root.Key, root.Generation)
			if err == nil && tag.RowsAffected() != 2 {
				err = fmt.Errorf("emptied the needs of %d tasks of %s, want d's and z's", tag.RowsAffected(), root.Key)
			}
			return err
		})
		rebooted(t, pool)
		joinFactSpent(t, "the boot", apply("boot", intake.DaemonBooted{Boot: 1}))
		if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.Reason != sinksHoldReason {
			t.Fatalf("%s after the boot stands %s, want held for its plan's unrecorded needs: the case's premise", root.Key, sinksSeen(t, pool, engine, root.Key))
		}
		joinFactSpent(t, "the end of d's join on the held issue", apply("task-joined", joined(root)))
		if d := tasksOf(t, pool, engine, root.Key)["d"]; d.State != record.TaskRunning || d.Place != stepPlace(1) || d.StepWait != record.StepWaitNone {
			t.Fatalf("task d after the end of its join stands %s at %+v waiting for %q, want running at step 1, waiting for nothing", d.State, d.Place, d.StepWait)
		}
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleTester); len(starts) != 0 {
			t.Fatalf("the tester's starts of the held %s = %+v, want none until the version that ends the hold", root.Key, starts)
		}
		rebooted(t, pool)
		joinFactSpent(t, "a boot during the hold", apply("boot-held", intake.DaemonBooted{Boot: 2}))
		var dRuns int
		seedRecord(t, pool, func(tx pgx.Tx) error {
			runs, err := record.NewStore().OpenRuns(t.Context(), tx, []string{root.Key})
			for _, run := range runs {
				if run.Ref.Place().Task == "d" {
					dRuns++
				}
			}
			return err
		})
		if dRuns != 0 {
			t.Fatalf("a boot during the hold opened %d runs of d's step, want none: the version that ends the hold makes d's start", dRuns)
		}
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleTester); len(starts) != 0 {
			t.Fatalf("the tester's starts of the held %s after a boot = %+v, want none until the version", root.Key, starts)
		}
		mustTake(t, "the version that ends the hold", apply("version-2", laterVersion(t, root.Key, root.Generation, 2,
			keyed(t, "c", "", []string{"reviewer"}), keyed(t, "m", "", []string{"implementer:k"}), keyed(t, "y", "", []string{"implementer:k", "tester:y"}),
			keyed(t, "d", "", []string{"tester"}), keyed(t, "z", "", []string{"implementer", "tester:zt"}, "c", "m", "y", "d"))))
		if issue := issueOf(t, pool, engine, root.Key); issue.Phase == phase.Held {
			t.Fatalf("%s after the version stands %s, want the hold ended", root.Key, sinksSeen(t, pool, engine, root.Key))
		}
		rebooted(t, pool)
		joinFactSpent(t, "a boot after the version", apply("boot-3", intake.DaemonBooted{Boot: 3}))
		starts := roleStartsOf(t, pool, root.Key, claim.RoleTester)
		if len(starts) != 1 {
			t.Fatalf("the tester's starts of %s after the version and a boot = %+v, want d's one", root.Key, starts)
		}
		assertStartOf(t, starts[0], "d")
	})
	t.Run("control: a plan whose needs are recorded", func(t *testing.T) {
		t.Parallel()
		pool, _, root, apply := waitingSteps(t)
		joinFactSpent(t, "the end of d's join", apply("task-joined", joined(root, "c")))
		starts := roleStartsOf(t, pool, root.Key, claim.RoleTester)
		if len(starts) != 1 {
			t.Fatalf("the tester's starts of %s after the end of d's join = %+v, want d's one at once", root.Key, starts)
		}
		assertStartOf(t, starts[0], "d")
	})
}

func TestAnAgentsCallOnAPlanOfTwoSinksIsRefusedUpFront(t *testing.T) {
	t.Parallel()
	const (
		changedNothing = "This call changed nothing, and sending it again changes nothing while the hold stands"
		workerWaits    = "keep your work, end this turn, and wait for the architect to register the version of the plan that ends the hold"
		architectFirst = "the issue's architect registers the version of the plan that ends the hold first (register_plan)"
		completionOnly = "send this same completion again"
	)
	type callRead struct {
		run   record.StepRef
		by    claim.Token
		entry record.StepEntry
	}
	calls := []struct {
		name string
		says string
		fact func(root record.Issue, read callRead) intake.Fact
	}{
		{"phase_backward", workerWaits, func(root record.Issue, _ callRead) intake.Fact {
			return intake.BackwardMove{Issue: root.Key, Requester: claim.RoleReviewer, To: phase.Implementing, Reason: "the review found a defect"}
		}},
		{"phase_backward by the architect", architectFirst, func(root record.Issue, read callRead) intake.Fact {
			return intake.BackwardMove{Issue: root.Key, Requester: claim.RoleArchitect, To: phase.Implementing, Reason: "the acceptance found a gap",
				By: read.by, Generation: root.Generation, Entry: read.entry}
		}},
		{"signoff", architectFirst, func(root record.Issue, read callRead) intake.Fact {
			return intake.SignOff{Issue: root.Key, By: read.by, Generation: root.Generation, Entry: read.entry}
		}},
		{"retro_report", workerWaits, func(root record.Issue, _ callRead) intake.Fact { return intake.RetroReport{Issue: root.Key} }},
		{"stop_task", architectFirst, func(root record.Issue, read callRead) intake.Fact {
			return intake.TaskStopped{Issue: root.Key, Task: "a", By: read.by, Generation: root.Generation}
		}},
		{"report_defect", architectFirst, func(root record.Issue, _ callRead) intake.Fact {
			return intake.DefectReport{Issue: root.Key, Text: "a defect"}
		}},
		{"withdraw_defect", architectFirst, func(root record.Issue, _ callRead) intake.Fact {
			return intake.DefectWithdrawal{Issue: root.Key, Defect: 1, Reason: "not a defect"}
		}},
		{"close_root", architectFirst, func(root record.Issue, read callRead) intake.Fact {
			return intake.CloseRoot{Issue: root.Key, By: read.by, Generation: root.Generation}
		}},
		{"wait_for", workerWaits, func(_ record.Issue, read callRead) intake.Fact {
			return intake.WaitDeclared{Run: read.run, ID: "w1", WaitingOn: "a person", WakeAt: stepClock.Add(time.Hour), At: stepClock}
		}},
		{"retry_or_escalate: a retry", architectFirst, func(root record.Issue, read callRead) intake.Fact {
			return intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Reason: "go on", By: read.by, Generation: root.Generation}
		}},
		{"retry_or_escalate: an escalation", architectFirst, func(root record.Issue, read callRead) intake.Fact {
			return intake.RetryOrEscalate{Issue: root.Key, Decision: intake.EscalateDecision, Reason: "the plan looks wrong", By: read.by,
				Generation: root.Generation}
		}},
		{"retry_or_escalate: a retry naming a running task", architectFirst, func(root record.Issue, read callRead) intake.Fact {
			return intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Reason: "go on", Task: "b", By: read.by,
				Generation: root.Generation}
		}},
	}
	for _, tc := range []struct {
		name  string
		shape mergeShape
		held  bool
	}{
		{name: "held", held: true, shape: mergeShape{tasks: []planTask{atMerge("a", record.TaskRunning), atMerge("b", record.TaskRunning)}}},
		{name: "control: one sink", shape: mergeShape{tasks: []planTask{atStep("a", record.TaskDone), atMerge("b", record.TaskRunning, "a")}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, root, _ := seedMergeShape(t, tc.shape)
			read := callRead{by: claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect)), entry: openStepOf(t, pool, engine, root.Key)}
			seedRecord(t, pool, func(tx pgx.Tx) error {
				runs, err := record.NewStore().OpenRuns(t.Context(), tx, []string{root.Key})
				if len(runs) > 0 {
					read.run = runs[0].Ref
				}
				return err
			})
			started := startsWritten(t, pool, root.Key)
			for i, call := range calls {
				result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "api", fmt.Sprintf("call-%d", i), call.fact(root, read), engine, admissionStub{})
				refused := err == nil && result.Refusal != nil && result.Refusal.Code == sinksHeldCode
				switch {
				case tc.held && (!refused || !result.Unspent || !strings.Contains(result.Refusal.Message, sinksVersionWords)):
					t.Errorf("%s on the held %s answered %+v (refusal %+v, error %v), want refused %s unspent with the words that name the version",
						call.name, root.Key, result, result.Refusal, err, sinksHeldCode)
				case tc.held && (!strings.Contains(result.Refusal.Message, changedNothing) || !strings.Contains(result.Refusal.Message, call.says) ||
					strings.Contains(result.Refusal.Message, completionOnly)):
					t.Errorf("%s on the held %s was told %q, want %q and %q, and never %q, the completion's own instruction",
						call.name, root.Key, result.Refusal.Message, changedNothing, call.says, completionOnly)
				case !tc.held && refused:
					t.Errorf("%s on the one-sink %s was refused %+v, want no answer of the hold", call.name, root.Key, result.Refusal)
				}
			}
			if tc.held {
				heldForSinks(t, pool, engine, root.Key, "after the refused calls", phase.Merging)
				if now := startsWritten(t, pool, root.Key); now != started {
					t.Errorf("%s had %d step starts before the refused calls and %d after them, want none added", root.Key, started, now)
				}
			}
		})
	}
}

func startsWritten(t *testing.T, pool *pgxpool.Pool, key string) int {
	t.Helper()
	var starts int
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `select count(*) from step_starts where issue = $1`, key).Scan(&starts)
	})
	return starts
}

func TestTheBootHoldsOnlyAPlanWhoseStoredNeedsAreAllEmpty(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		tasks []planTask
		held  bool
	}{
		{name: "control: two tasks with no needs recorded", held: true,
			tasks: []planTask{atMerge("a", record.TaskRunning), atMerge("b", record.TaskRunning)}},
		{name: "two tasks that no task needs, with the plan's needs recorded",
			tasks: []planTask{atStep("a", record.TaskDone), atMerge("b", record.TaskRunning, "a"), atMerge("c", record.TaskRunning)}},
		{name: "control: a plan of one task",
			tasks: []planTask{atMerge("a", record.TaskRunning)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, root, _ := seedMergeShape(t, mergeShape{tasks: tc.tasks})
			if tc.held {
				heldForSinks(t, pool, engine, root.Key, "after the boot", phase.Merging)
				return
			}
			if issue := issueOf(t, pool, engine, root.Key); issue.Hold != nil && issue.Hold.Reason == sinksHoldReason {
				t.Fatalf("%s after the boot stands %s, want it not held for its plan", root.Key, sinksSeen(t, pool, engine, root.Key))
			}
			if held := noticesOf(t, pool, root.Key, "held"); len(held) != 0 {
				t.Fatalf("the boot told %s's architect %+v, want no held notice", root.Key, held)
			}
		})
	}
}

func TestTheOneTaskThatNoTaskNeedsAtItsMergeIsNotHeld(t *testing.T) {
	t.Parallel()
	pool, engine, root, _ := seedMergeShape(t, mergeShape{tasks: []planTask{atStep("a", record.TaskDone), atMerge("b", record.TaskRunning, "a")}})
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Merging || issue.Hold != nil {
		t.Fatalf("%s after the boot stands %s, want merging, unheld", root.Key, sinksSeen(t, pool, engine, root.Key))
	}
	mustSpend(t, "the merge of b's pull request", applyFacts(t, pool, engine)("merged-b",
		intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 45, MergeSHA: "merge-b", HeadSHA: "head-b"}))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Verifying && issue.Phase != phase.Done || issue.Hold != nil {
		t.Fatalf("%s after the merge of b's pull request stands %s, want verifying or done, unheld", root.Key, sinksSeen(t, pool, engine, root.Key))
	}
}
