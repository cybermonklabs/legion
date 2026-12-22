package workflow

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// The words this file reads are written out, not taken from the record, so the same file runs
// against a daemon before the hold, whose record has no such names, and fails there on what that
// daemon does: the reason a held issue's copy carries (record.HoldPlanSinks), the code its refusal
// of a completion carries (record.PlanSinksHeldCode), the line the hold's beginning logs and the line
// each refused completion logs.
const (
	sinksHoldReason  = "plan-sinks"
	sinksHeldCode    = "PLAN_SINKS_HELD"
	sinksHeldLine    = "workflow: this release holds an issue whose plan of two or more tasks records no needs"
	sinksRefusedLine = "workflow: a completion of an issue held for its plan's unrecorded needs is refused"
	// sinksVersionWords is the part of the hold's words (record.PlanSinksWords) that names what
	// ends it, which the architect's notice, the refusal of a completion and the status write of a
	// person's todo on the held root all carry.
	sinksVersionWords = "registers a new version of the plan (register_plan)"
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

// A plan of two tasks with every stored needs array empty (record.NeedsUnrecorded), which no writer
// of this release stores, written to its rows directly, holds its issue where its state is loaded,
// and the workflow core steps none of its work. Before the hold, the pass of b's implementation,
// b's last step, moved b on through the core's move past its last step, as no task of such a plan
// merges: on a run of the earlier rule b ended done, and the issue with it, with no merge and no
// linger; on a run of task attestation b ended passed beside a, each waiting for a merge's gate
// that no task holds, with nothing left to move either. Now the completion is refused
// PLAN_SINKS_HELD, unspent, b stands running at its step, the issue is held for the plan from
// implementing, its architect is told the version once, and the log holds one line of the hold's
// beginning and one line for each refused call: the same completion sent three times writes three
// lines of refusal, one line of the hold and one notice, and a boot after them writes no line of
// either.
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
// its plan's unrecorded needs is refused a completion whose words name the stored tasks, a and b,
// say that none of them has needs, and keep each with no needs while adding one task that needs a
// and b. The version an architect would write from the plan's document, in which b needs a, is
// refused: b is running, and a later version can change only its text. The version the words
// name, a and b kept with no needs and c needing a and b, is taken and ends the hold, and b's
// completion, refused while the hold stood and left unspent, is taken when sent again: b is done
// at its last step, no longer the issue's merge, and c, whose needs are then done, starts.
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

// A head that moves while its issue is held for its plan's unrecorded needs asks no read of
// GitHub's merge state then: the workflow core decides every read and steps nothing of a held
// issue. The version that ends the hold hands the core each open pull request of the issue
// (readAfterSinksHold), and the core asks the read of b's, whose head moved and whose answer the
// move cleared; a's, whose head the record holds GitHub's answer for, asks none, and neither does
// #47, open and unread on a branch no task holds, as an earlier run leaves one, which is no pull
// request of the issue's set. The fault: no event at the hold's end, so b's new head stays unread
// until a later fact or the next boot.
func TestAHeadThatMovedDuringASinksHoldIsReadWhenTheHoldEnds(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _, root, implemented := seedSinks(t, pool, sinksCase{pool: migratedPool, passed: record.TaskDone})
	var asked []string
	engine.cfg.ReadMergeState = func(pr PullRequestKey) { asked = append(asked, prName(pr.Repo, pr.Number)) }
	if _, err := pool.Exec(t.Context(), `update pull_requests set merge_state = 'clean' where issue = $1`, root.Key); err != nil {
		t.Fatalf("record GitHub's answer for the heads of a and b: %v", err)
	}
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 47,
		Branch: "legion/LEGION-208.retired", HeadSHA: "head-retired", Failing: []string{}})
	// seedPR records an unread seed as clean; #47 must stand unread, or the hold's end would skip it
	// for its answer and the control would pass for that reason alone.
	if _, err := pool.Exec(t.Context(), `update pull_requests set mergeability = '', merge_state = '' where repo = $1 and number = 47`,
		"sjawhar/legion"); err != nil {
		t.Fatalf("clear GitHub's answer on #47: %v", err)
	}
	if off := storedPullRequest(t, pool, "sjawhar/legion", 47); off == nil || off.State != record.PullRequestOpen ||
		off.MergeState != record.MergeStateUnread || off.Linked || off.Task != "" || off.Issue != root.Key {
		t.Fatalf("UNKNOWN: #47 is %+v, want it open, unread, unlinked, of no task, %s's: the case's premise", off, root.Key)
	}
	if result := complete(t, pool, engine, "b-implemented", implemented); result.Refusal == nil || result.Refusal.Code != sinksHeldCode {
		t.Fatalf("UNKNOWN: b's implementer's completion = %+v (refusal %+v), want refused %s: the case's premise",
			result, result.Refusal, sinksHeldCode)
	}
	b := storedPullRequest(t, pool, "sjawhar/legion", 45)
	if b == nil || b.HeadSHA != "head-b" || b.MergeState != record.MergeStateClean {
		t.Fatalf("UNKNOWN: b's pull request is %+v, want sjawhar/legion#45 at head-b, answered clean: the case's premise", b)
	}
	apply := applyFacts(t, pool, engine)
	mustSpend(t, "the synchronize of b's pull request during the hold", apply("synchronize-45", intake.PullRequestSynchronized{
		Repo: "sjawhar/legion", Number: 45, Branch: b.Branch, Base: b.Base, Before: "head-b", HeadSHA: "head-b2",
		Sender: "a-writer", UpdatedAt: stepClock.Add(time.Hour)}))
	if moved := storedPullRequest(t, pool, "sjawhar/legion", 45); moved == nil || moved.HeadSHA != "head-b2" || moved.MergeState != record.MergeStateUnread {
		t.Fatalf("UNKNOWN: b's pull request after the synchronize is %+v, want head-b2 with no answer: the case's premise", moved)
	}
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || len(asked) != 0 {
		t.Fatalf("UNKNOWN: after the synchronize %s stands %s and asked the reads %v, want held and none: the case's premise",
			root.Key, sinksSeen(t, pool, engine, root.Key), asked)
	}
	mustTake(t, "version 2, which ends the hold", apply("version-2", laterVersion(t, root.Key, root.Generation, 2,
		keyed(t, "a", "", []string{"implementer"}), keyed(t, "b", "", []string{"implementer"}),
		keyed(t, "c", "", []string{"tester"}, "a", "b"))))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase == phase.Held {
		t.Fatalf("UNKNOWN: %s after version 2 stands %s, want the hold ended: the case's premise", root.Key, sinksSeen(t, pool, engine, root.Key))
	}
	if want := []string{"sjawhar/legion#45"}; !slices.Equal(asked, want) {
		t.Fatalf("the version that ends the hold asked the reads %v, want %v: b's head moved during the hold, a's did not", asked, want)
	}
}

// The daemon's start read asks the workflow core, for each open pull request, whether a settlement
// of its recorded head owes a read (Engine.StartupPullRead), in the listing's read-only transaction
// (internal/daemon's issuesInWorkflow), after the boot held each issue whose plan records no needs
// (holdSinksAtBoot). The core steps nothing of an issue held for its plan's unrecorded needs, so none
// of its pull requests owes one: the query answers false with no error (Events.StartupPullRead,
// heldRead), where an error would count the pull request owed and log a warning at each start. The
// control is the same plan with b needing a, which the boot holds not, and answers with no error.
// The fault: the held load's refusal returned as the error.
func TestTheStartReadOfAPullRequestOfASinksHeldIssueOwesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		bNeeds []string
		held   bool
	}{
		{"a plan of two sinks, held", nil, true},
		{"a plan of one sink, not held", []string{"a"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine, _, root, _ := seedSinks(t, pool, sinksCase{pool: migratedPool, passed: record.TaskDone, bNeeds: tc.bNeeds})
			rebooted(t, pool)
			applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})
			if held := issueOf(t, pool, engine, root.Key).Phase == phase.Held; held != tc.held {
				t.Fatalf("UNKNOWN: %s held=%t after the boot, want %t: the case's premise (%s)", root.Key, held, tc.held,
					sinksSeen(t, pool, engine, root.Key))
			}
			b := storedPullRequest(t, pool, "sjawhar/legion", 45)
			if b == nil {
				t.Fatal("UNKNOWN: the record holds no sjawhar/legion#45 for b: the case's premise")
			}
			var owed bool
			err := store.TransactWith(t.Context(), pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				owed, err = engine.StartupPullRead(ctx, tx, *b)
				return err
			})
			if err != nil || owed {
				t.Fatalf("the start read of b's pull request = %t, %v; want false and no error", owed, err)
			}
		})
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

// Whichever write first puts an issue in the hold of its plan's tasks that no task needs begins it:
// a write of the issue that is no load, boot or first step (the aggregate write, WriteIssue, as
// admission's re-admission of an orphan with a carried plan and the engine's moves of a task make
// it) holds the issue of TestAPlanOfTwoSinksHoldsItsIssueWhereItsStateIsLoaded's earlier rule, tells
// its architect once and logs one line of the hold's beginning; a second write finds it held and
// does neither again. Before, only the check of the load, the boot and the first step began the
// hold, so a hold another write derived first was written with no notice and no line.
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

// The hold of a plan's tasks that no task needs stands only while the issue's change has not
// merged (record.ChangeMerged), and never where one of them takes the issue's merge
// (record.MergingTaskOf). An issue in verifying has merged its change, and a version registered
// there is kept as a request rather than written, so a hold there could not end; an issue at its
// merge whose one such task there has every other done merges that task. Of a plan of two such
// tasks, a done and b at its merge, running or done with the issue's own state verifying, neither
// issue is held: the hold answers no refusal, the issue stands where its tasks put it, nobody is
// told and no line is logged.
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

// mergeShape is a plan the merge tests below seed on LEGION-208 at merging: each task one
// implementer's step, each standing as the shape gives it, and each task at its merge with its own
// open pull request (seedTaskPRs, numbered from 44 in the order of tasks) and its merger's run open
// at the merge under a claim of its own. The issue's copy is written at merging with no hold, where
// the release before the hold left it, so the hold is the boot's to begin; the boot then holds the
// issue where the plan gives no one task the merge.
type mergeShape struct {
	attests bool
	tasks   []planTask
}

// seedMergeShape seeds shape and boots over it, and answers the engine, the issue and the merger
// claim of each task at its merge, by task.
func seedMergeShape(t *testing.T, shape mergeShape) (*pgxpool.Pool, *Engine, record.Issue, map[string]claim.Token) {
	t.Helper()
	pool := migratedPool(t)
	if shape.attests {
		pool = attestationPool(t)
	}
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Merging)
	seedTasks(t, pool, root.Key, root.Generation, shape.tasks...)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if shape.attests {
			if err := records.MarkRunStarted(t.Context(), tx, root.Key, root.Generation, root.Key, stepClock, true); err != nil {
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

// atMerge is task id, one implementer's step of an agent of its own, standing at its merge in state.
func atMerge(id string, state record.TaskState, needs ...string) planTask {
	return planTask{id: id, steps: []string{"implementer"}, agents: []claim.Agent{claim.Agent("implementer-" + id)}, needs: needs,
		state: state, place: record.TaskPlace{Kind: record.PlaceMerge}}
}

// atStep is task id at its first step in state.
func atStep(id string, state record.TaskState) planTask {
	return planTask{id: id, steps: []string{"implementer"}, agents: []claim.Agent{claim.Agent("implementer-" + id)}, state: state, place: stepPlace(1)}
}

// heldForSinks fails the test unless key stands held for its plan's tasks that no task needs, from
// from where from names a phase, its architect told once, and no merger started.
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

// (a) Two tasks that no task needs, each at its merge: neither takes the issue's merge
// (record.MergingTaskOf), so the issue is held at merging, its architect told, and no merger starts
// (LEGION's ruling of 2026-12-20). Before, the issue stood at merging unheld, and a merger started
// for a merge that was not the issue's.
func TestTwoTasksThatNoTaskNeedsAtTheirMergesStartNoMerger(t *testing.T) {
	t.Parallel()
	pool, engine, root, _ := seedMergeShape(t, mergeShape{tasks: []planTask{atMerge("a", record.TaskRunning), atMerge("b", record.TaskRunning)}})
	heldForSinks(t, pool, engine, root.Key, "after the boot", phase.Merging)
}

// (b) One task that no task needs at its merge while another has work: here a's steps passed and a
// waits, on a run of task attestation, so the issue stands at merging and b does not take its merge
// (record.MergingTaskOf). The issue is held at merging, its architect told, and no merger starts.
// Before, it stood at merging unheld.
func TestOneTaskAtItsMergeWhileAnotherHasWorkStartsNoMerger(t *testing.T) {
	t.Parallel()
	pool, engine, root, _ := seedMergeShape(t, mergeShape{attests: true, tasks: []planTask{atStep("a", record.TaskPassed), atMerge("b", record.TaskRunning)}})
	heldForSinks(t, pool, engine, root.Key, "after the boot", phase.Merging)
}

// (c) A person merges on GitHub the pull request of one of the tasks of a held issue that stands at
// its merge: the merge read takes the task whose own pull request merged, which is done at its merge
// with its merger's run ended, so nothing is stranded; the issue stays held, its one notice standing,
// as no one task takes its merge yet, and no merger starts. The merge's own write keeps the hold:
// where a's steps passed, a and b both stand finished, which derives done, and the issue's record,
// which shows no merge of the issue, holds it from merging all the same, so no write between ends the
// hold and a later write begins it again with a second notice and line. Before, the merge of b was
// read as no task's merge, or as the issue's; and then the merge's write put the issue at done with
// nothing merged, and the settle's write held it again, telling the architect a second time.
func TestAPersonsMergeOfAHeldTasksPullRequestMovesThatTaskOn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		shape mergeShape
	}{
		{name: "two at their merges", shape: mergeShape{tasks: []planTask{atMerge("a", record.TaskRunning), atMerge("b", record.TaskRunning)}}},
		{name: "one at its merge while another has passed its steps", shape: mergeShape{attests: true,
			tasks: []planTask{atStep("a", record.TaskPassed), atMerge("b", record.TaskRunning)}}},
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

// The merge of a held task's pull request ends the stacked-check wait of another issue on its
// branch, as every other path of the merge handler does (openStackedChecks): that wait belongs to
// the issue whose own pull request merged into the branch, is no part of the hold of the task's
// issue, and nothing else opens it. Here LEGION-209, done, merged its own pull request into b's
// branch and waits for that branch; the person's merge of b spends the wait and opens LEGION-209's
// production check on b's merge. Before, the held path returned before openStackedChecks and the
// wait stood for ever. The control is the one-sink plan of (d), whose merge path always opened it.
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

// A person's todo on a root held for its plan's tasks that no task needs is taken: the fact does
// not fail, nothing of the root starts, the hold stands with its one notice, and the status the
// record keeps goes back over the todo with the words that name the version that ends the hold.
// Before, the release of a held root read the task that merges, which such a plan has not got, and
// the fact failed with "its plan of 2 tasks holds no one task that merges", so a person could not
// move the board at all. The control that the release itself still works is the todo on a root
// held for a stopped task, which starts that task again (held_task_test.go's todo cases).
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

// The architect's retry of a held task of a root whose plan has other than one task that no task
// needs is refused with the hold's own words, which name the version that ends it, and starts
// nothing. Before, the retry read the task's own hold alone: a stopped task answered the stop's
// refusal, which names a version that changes that task, and a task held for a failed claim was
// no plan hold at all, so the retry started its step again on an issue the core steps nothing of
// and the start was lost. The control is the same retry on a one-sink plan, which is no plan hold
// and starts the stopped task's step again (held_task_test.go).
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

// The operator's restart of a role of an issue held for its plan's tasks that no task needs is
// refused PLAN_SINKS_HELD with the hold's own words, before any scope is read, whatever the role:
// one that runs a step of the plan (the merger of b) and one that runs none (the implementer).
// Before, the restart of a role that runs no step read the task that stands where the issue stands,
// fell back on the task that merges, which such a plan has not got, and the fact failed with "its
// plan of 2 tasks holds no one task that merges"; on main, with no hold, the same restart of the
// implementer is answered PHASE_NOT_RESTARTED and that of the merger starts the merger again. The
// control is the one-sink plan of (d), which is not held: its restart of the implementer is answered
// by the phase rule, never by the hold, and the fact does not fail.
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

// A fact that is no agent's call, whose move hands the workflow core a start of an issue held for
// its plan's unrecorded needs, is applied, and the start waits for the version that ends the hold,
// which makes it once. The fact here is the end of task d's join (intake.TaskJoined, the
// task_branch row's answer), which starts d's step as a GitHub review or merge that moves a task
// does, through the same hand-off (giveStarts). Before, the core's refusal of that start failed the
// whole fact, which intake would give up within the hour (its giveUpDue), losing what the fact
// carried. The held plan is waitingSteps' with every needs array emptied (record.NeedsUnrecorded),
// and d's join names no needs, as such a plan's join does; the version that ends the hold keeps
// every started task with no needs, y with its own tester as waitingSteps stores it, and gives z,
// never started, the needs of the four others; z keeps its own tester, since the workflow refuses a
// task no step attests whose needs a version changes. The control is waitingSteps' own plan, whose
// needs are recorded, z needing m, y and d: its join end starts d's tester at once.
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
		// A boot during the hold opens no run of d's step (OpenUncountedRuns): an open run there
		// would read as d's start made, and the version below would start nothing.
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

// Each agent's call that moves the work of an issue, or records an act of it, is refused up front
// on an issue held for its plan's tasks that no task needs (sinksHeldCall): 409 PLAN_SINKS_HELD,
// unspent, with the hold's words and an instruction that fits the call, and nothing of it written,
// no start among it. No such call is told to send a completion again, which is the completion's
// instruction alone: a worker's call is told to keep its work and wait, an architect's to register
// the version first, and each that the call changed nothing and sending it again changes nothing
// while the hold stands. The architect's retry and escalation are among them, with no task named
// and with a running task named: the hold is the issue's, so no task of the plan stands held or
// stopped for them to choose. Each architect's fact carries what its route builds it from: the
// owning architect's claim, the generation it read, and for a sign-off or the architect's move
// back the open run it read (record.Store.OpenStep, as api's signOff and phaseBackward read it),
// since the record judges each of those before the hold (requestRefusal). The control is the same
// call on a plan of one such task, which the hold does not answer, whatever its handler makes of
// it.
func TestAnAgentsCallOnAPlanOfTwoSinksIsRefusedUpFront(t *testing.T) {
	t.Parallel()
	const (
		changedNothing = "This call changed nothing, and sending it again changes nothing while the hold stands"
		workerWaits    = "keep your work, end this turn, and wait for the architect to register the version of the plan that ends the hold"
		architectFirst = "the issue's architect registers the version of the plan that ends the hold first (register_plan)"
		completionOnly = "send this same completion again"
	)
	// callRead is what a call's route read before its fact: the open run of the worker that calls
	// (run), and for an architect's request the owning architect's claim (by) and the open run of
	// the step the issue stands in (entry).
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

// startsWritten is how many step starts the record holds of key, of every generation: a start the
// engine made writes one (record.Store.StartStep).
func startsWritten(t *testing.T, pool *pgxpool.Pool, key string) int {
	t.Helper()
	var starts int
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `select count(*) from step_starts where issue = $1`, key).Scan(&starts)
	})
	return starts
}

// taskBranch is the branch the record gave task of key at generation 1 (seedTaskPRs).
func taskBranch(t *testing.T, pool *pgxpool.Pool, key, task string) string {
	t.Helper()
	var branch string
	seedRecord(t, pool, func(tx pgx.Tx) error {
		stored, err := record.NewStore().Plan(t.Context(), tx, key, 1)
		if err != nil {
			return err
		}
		row, ok := stored.TaskOf(task)
		if !ok {
			return fmt.Errorf("%s has no task %s", key, task)
		}
		branch = row.Branch
		return nil
	})
	if branch == "" {
		t.Fatalf("task %s of %s has no branch", task, key)
	}
	return branch
}

// The boot holds only a plan of two or more tasks with every stored needs array empty
// (record.NeedsUnrecorded), which no writer of this release stores. A plan whose needs are
// recorded is never held, whatever number of its tasks no task needs: the red case is a plan of a
// done, b at its merge needing a, and c at its merge, so b and c are two tasks that no task needs,
// which intake refuses today (plan.Supported) and the work that makes several such tasks legal
// will store; seedTasks writes it to its rows directly. Before, the boot held it for its two such
// tasks. A plan of one task is not held either. The held control is a plan of a and b at their
// merges with no needs.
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

// (d) The control of (a), (b) and (c): a plan of one task that no task needs, b needing a, a done
// and b at its merge, is not held at the boot, and the merge of b's pull request moves the issue on
// to verifying or done.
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
