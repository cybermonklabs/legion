package workflow

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The testing move runs for each task of a plan on the head that task's tester tested, under the
// plan's per-task design.
// Tasks a and b each stand at their tester's step, `implementer tester reviewer` of agents of
// their own, and each has its own pull request on its own branch: a's #44 on legion/LEGION-208.a at
// headOne, b's #45 on legion/LEGION-208.b at headTwo; z needs both and waits. Each tester completes
// at its own task's head with no verdict, and each move waits at its completion.
//   - One check.state_changed event decides each task by the states at its own head, in task id
//     order: k1 passes at a's head and fails at b's, and each tester's record names serial 3, which
//     the daemon does not hold yet. The event of serial 3, of a head neither task tested, reaches
//     that fence: a moves on to its reviewer's step and b goes back to its implementer's step, whose
//     task names k1 and b's head and not a's. a's start and its notice come before b's.
//   - A head move of one pull request decides again only for the task whose branch it is on: reading
//     every check, each move waits for k3 at its own head, a check a CI job runs whose job has not
//     ended there. b's pull request is closed at another head first, a fact that records that head
//     and decides no move. The synchronize of a's pull request to a new head leaves both tasks at
//     their testers' steps with no start, and owes one read of a's pull request; that read,
//     answered after a's completion at the new head, sends a back to its implementer's step naming
//     k3, a's tested head and its new head, and leaves b at its tester's step with its one wait.
//   - A state at one task's head never counts for the other: each move waits for k1, held in each
//     head's set with no state. k1 passing at a's head moves a on and leaves b waiting, with no start.
//
// The faults it catches, each in its own part: a state event that decides only the first task in
// testing (its control: redecideTesting returns once it has decided one task, so b stays at its
// tester's step in the first part); a head move that decides every task in testing (its control:
// pullRequestSynchronized calls redecideTesting on the issue in place of redecideTestingOn on the
// pull request's task, a decision of no head move, so no read of a's pull request is owed in the
// second part); and a move that reads the states at another task's head (its control:
// decideTesting reads the first task's tested head for every task, so b moves on in the third part
// and in the first, and in the second its completion's notice names a's head).
func TestTheTestingMoveDecidesEachTaskOnItsOwnHead(t *testing.T) {
	t.Parallel()
	const (
		key              = "LEGION-208"
		headA, headB     = headOne, headTwo
		branchA, branchB = "legion/LEGION-208.a", "legion/LEGION-208.b"
		// untested is the head of the first part's one state event, which neither task tested;
		// movedA is the head a's pull request moves to in the second part, and closedB the head b's
		// is closed at there.
		untested = headThree
		movedA   = "4444444444444444444444444444444444444444"
		closedB  = "5555555555555555555555555555555555555555"
	)
	tested := func(t *testing.T) (*pgxpool.Pool, *Engine, func(string, intake.Fact) intake.Result) {
		t.Helper()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Testing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer", "tester", "reviewer"}, agents: []claim.Agent{"implementer", "tester", "reviewer"},
				state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "b", steps: []string{"implementer", "tester", "reviewer"}, agents: []claim.Agent{"implementer-2", "tester-2", "reviewer-2"},
				state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
		for _, task := range []struct {
			id, branch, head string
			number           int
		}{{"a", branchA, headA, 44}, {"b", branchB, headB, 45}} {
			seedTaskBranch(t, pool, root.Key, task.id, task.branch)
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: statesRepo, Number: task.number,
				Branch: task.branch, HeadSHA: task.head, Failing: []string{}})
		}
		return pool, engine, applyFacts(t, pool, engine)
	}
	// complete is the completion of task's tester's step at head, its test record naming serial and
	// no verdict, and its summary naming the task, so each notice of its move reads whose it is.
	complete := func(t *testing.T, apply func(string, intake.Fact) intake.Result, task, head string, serial int64) {
		t.Helper()
		agent := claim.Agent("tester")
		if task == "b" {
			agent = "tester-2"
		}
		fact := completedBy(t, key, claim.RoleTester, agent, task, "")
		fact.Commit, fact.StatesSerial, fact.Summary = head, new(serial), "Tested "+task+"."
		mustTake(t, "the completion of task "+task+"'s tester", apply(task+"-tested", fact))
	}
	// standAt fails unless a and b stand running at the steps aAt and bAt.
	standAt := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, aAt, bAt int) {
		t.Helper()
		tasks := tasksOf(t, pool, engine, key)
		assertTask(t, tasks, "a", record.TaskRunning, stepPlace(aAt))
		assertTask(t, tasks, "b", record.TaskRunning, stepPlace(bAt))
	}
	// started fails unless the starts of the outbox are want, oldest first, each read as its role
	// and the plan task it starts, and answers them.
	started := func(t *testing.T, pool *pgxpool.Pool, want ...string) []record.SuperviseRequest {
		t.Helper()
		starts := superviseRowsOf(t, pool, key, "start")
		var got []string
		for _, start := range starts {
			got = append(got, string(start.Role)+" of "+start.PlanTask)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("the starts are %q, want %q", got, want)
		}
		return starts
	}
	// finished fails unless the phase-finished notices are want, oldest first, each read for its
	// role, phase, summary, head, wait and failing checks, so the order of the moves is read too.
	finished := func(t *testing.T, pool *pgxpool.Pool, want ...record.Notice) {
		t.Helper()
		var got []record.Notice
		for _, notice := range noticesOf(t, pool, key, "phase-finished") {
			got = append(got, record.Notice{Kind: notice.Kind, Role: notice.Role, Phase: notice.Phase, Summary: notice.Summary,
				Head: notice.Head, WaitsFor: notice.WaitsFor, Waiting: notice.Waiting, Failing: notice.Failing})
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("the phase-finished notices are %+v, want %+v", got, want)
		}
	}
	// waits, passed and back are the tester's notice of task's move: a wait at head for waitsFor
	// and checks, a pass, and a move back from head naming failing.
	waits := func(task, head, waitsFor string, checks ...string) record.Notice {
		return record.Notice{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing, Summary: "Tested " + task + ".",
			Head: head, WaitsFor: waitsFor, Waiting: checks}
	}
	passed := func(task string) record.Notice {
		return record.Notice{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing, Summary: "Tested " + task + "."}
	}
	back := func(task, head string, failing ...record.FailingCheck) record.Notice {
		return record.Notice{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing, Summary: "Tested " + task + ".",
			Head: head, Failing: failing}
	}

	t.Run("one state event decides each task at its own head, in task order", func(t *testing.T) {
		pool, engine, apply := tested(t)
		applyStates(t, pool, engine, key, statesRepo, headA, 1, ofSet(passOf("k1", "tester"), "k1"))
		applyStates(t, pool, engine, key, statesRepo, headB, 2, ofSet(stateOf("k1", "no", "fail"), "k1"))
		complete(t, apply, "a", headA, 3)
		complete(t, apply, "b", headB, 3)
		standAt(t, pool, engine, 2, 2)
		started(t, pool)

		applyStates(t, pool, engine, key, statesRepo, untested, 3)
		standAt(t, pool, engine, 3, 1)
		starts := started(t, pool, "reviewer of a", "implementer of b")
		if task := starts[1].Task; !carriesWord(task, "k1") || !strings.Contains(task, headB) || strings.Contains(task, headA) {
			t.Fatalf("b's implementer's task %q does not name k1 at b's tested head %s alone", task, headB)
		}
		finished(t, pool, waits("a", headA, waitsForFence), waits("b", headB, waitsForFence),
			passed("a"), back("b", headB, failingOf("k1", "no", "fail")))
	})

	t.Run("a head move decides again only the task whose branch it is on", func(t *testing.T) {
		pool, engine, apply := tested(t)
		engine.cfg.TestingLeavesCI = false
		k3Waiting := ofSet(inCI(stateOf("k3", "no", "no_result"), "not_completed"), "k3")
		applyStates(t, pool, engine, key, statesRepo, headA, 1, k3Waiting)
		applyStates(t, pool, engine, key, statesRepo, headB, 2, k3Waiting)
		complete(t, apply, "a", headA, 2)
		complete(t, apply, "b", headB, 2)
		mustTake(t, "the close of b's pull request", apply("b-closed", intake.PullRequestClosed{Repo: statesRepo, Number: 45, HeadSHA: closedB}))
		standAt(t, pool, engine, 2, 2)
		started(t, pool)

		mustTake(t, "the synchronize of a's pull request", apply("a-synchronized", intake.PullRequestSynchronized{
			Repo: statesRepo, Number: 44, Branch: branchA, Before: headA, HeadSHA: movedA}))
		standAt(t, pool, engine, 2, 2)
		started(t, pool)
		if reads := len(issueOutboxOf(t, pool, key, string(record.OutboxKindTestingHeadRead))); reads != 1 {
			t.Fatalf("after the synchronize of a's pull request the outbox holds %d reads of a pull request, want one", reads)
		}
		mustTake(t, "the read of a's pull request", apply("a-read", intake.PullRequestMergeability{Repo: statesRepo, Number: 44, HeadSHA: movedA,
			Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, ReadAt: engine.now().Add(time.Second)}))
		standAt(t, pool, engine, 1, 2)
		starts := started(t, pool, "implementer of a")
		if task := starts[0].Task; !carriesWord(task, "k3") || !strings.Contains(task, headA) || !strings.Contains(task, movedA) {
			t.Fatalf("a's implementer's task %q does not name k3, a's tested head %s and its new head %s", task, headA, movedA)
		}
		k3 := failingOf("k3", "no", "no_result")
		k3.MovedTo = movedA
		finished(t, pool, waits("a", headA, waitsForChecks, "k3"), waits("b", headB, waitsForChecks, "k3"), back("a", headA, k3))
	})

	t.Run("a state at one task's head does not count for the other", func(t *testing.T) {
		pool, engine, apply := tested(t)
		k1Unread := ofSet(intake.DispatchCheckState{}, "k1")
		applyStates(t, pool, engine, key, statesRepo, headA, 1, k1Unread)
		applyStates(t, pool, engine, key, statesRepo, headB, 2, k1Unread)
		complete(t, apply, "a", headA, 2)
		complete(t, apply, "b", headB, 2)
		standAt(t, pool, engine, 2, 2)
		started(t, pool)

		applyStates(t, pool, engine, key, statesRepo, headA, 3, ofSet(passOf("k1", "tester"), "k1"))
		standAt(t, pool, engine, 3, 2)
		started(t, pool, "reviewer of a")
		finished(t, pool, waits("a", headA, waitsForChecks, "k1"), waits("b", headB, waitsForChecks, "k1"), passed("a"))
	})
}

// The testing move decides again on the task's own pull request alone (redecideTestingOn), though
// the facts of more pull requests than its own reach it: a linked pull request on a branch no task
// holds, and one of another repository, are read on the scope of the task that merges
// (pullRequestScope). Task a, `implementer tester reviewer`, the one task of its plan and so the
// task that merges, stands at its tester's step, and its own #42 on legion/LEGION-208 stands at the
// tested head. Reading every check, k3, a check a CI job runs, holds no result at that head; beside
// it the record holds a set of acme/widgets at the same head in which k3 passes. The tester
// completes at the tested head naming serial 2, which the daemon holds, so the move waits for k3.
// Each part starts from that record, and each linked pull request in it is one the issue links, a
// link the daemon took, open on fix/widget.
//   - The synchronize of sjawhar/legion#43, linked, to a new head, and then a GitHub read of #43
//     at that head answered after the completion, leave a at its tester's step with its one wait,
//     no start and no read of a pull request owed.
//   - So does the synchronize of acme/widgets#7, linked, to a new head.
//   - So does a reopen of sjawhar/legion#43, closed at its recorded head, at another head, with
//     GitHub's clock after the recorded one, which the reopen's fence takes, and then a read of #43
//     at that head answered after the completion.
//   - The synchronize of #42 to a new head leaves a at its tester's step and owes one read of #42;
//     that read, answered after the completion at the new head, sends a back to its implementer's
//     step naming k3, the tested head and #42's new head.
//
// The fault it catches is a move that decides again on whichever pull request a fact names (its
// control: redecideTestingOn decides on the pull request it is given, and reads the task's own only
// where it is given none). Under it the first and third parts owe a read of #43, and its read sends
// a back reading the waiting k3 as not passed at #43's new head while #42 still stands at the
// tested head; the second reads the states under acme/widgets, where k3 passes, and moves a on to
// its reviewer's step. The fourth part is the control that the task's own pull request still
// decides the move: a move that decides on no pull request a fact names leaves a at its tester's
// step there and owes no read.
func TestOnlyTheTasksOwnPullRequestMovesItsTestingStep(t *testing.T) {
	t.Parallel()
	const (
		key = "LEGION-208"
		// headTested is the head a's tester tested, at which a's own #42 stands until the last part
		// moves it to ownMoved.
		headTested, ownMoved = headOne, "4444444444444444444444444444444444444444"
		// Each linked pull request stands on linkedBranch, which no task holds, at linkedHead, and
		// moves to linkedMoved; otherRepo is the repository of the second part's.
		linkedBranch            = "fix/widget"
		linkedHead, linkedMoved = "6666666666666666666666666666666666666666", "7777777777777777777777777777777777777777"
		otherRepo               = "acme/widgets"
	)
	// waiting is the tester's notice of the move's wait at headTested for k3, which its completion
	// gives.
	waiting := record.Notice{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing, Summary: "Tested a.",
		Head: headTested, WaitsFor: waitsForChecks, Waiting: []string{"k3"}}
	// stands fails unless a stands running at step, the starts of the outbox are starts, oldest
	// first, each read as its role and the plan task it starts, and the phase-finished notices are
	// notices, oldest first, each read for its role, phase, summary, head, wait and failing checks.
	// It returns the starts.
	stands := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, step int, starts []string, notices ...record.Notice) []record.SuperviseRequest {
		t.Helper()
		assertTask(t, tasksOf(t, pool, engine, key), "a", record.TaskRunning, stepPlace(step))
		rows := superviseRowsOf(t, pool, key, "start")
		var got []string
		for _, start := range rows {
			got = append(got, string(start.Role)+" of "+start.PlanTask)
		}
		if !slices.Equal(got, starts) {
			t.Fatalf("the starts are %q, want %q", got, starts)
		}
		var told []record.Notice
		for _, notice := range noticesOf(t, pool, key, "phase-finished") {
			told = append(told, record.Notice{Kind: notice.Kind, Role: notice.Role, Phase: notice.Phase, Summary: notice.Summary,
				Head: notice.Head, WaitsFor: notice.WaitsFor, Waiting: notice.Waiting, Failing: notice.Failing})
		}
		if !reflect.DeepEqual(told, notices) {
			t.Fatalf("the phase-finished notices are %+v, want %+v", told, notices)
		}
		return rows
	}
	// tested is a at its tester's step, its tester completed at headTested and its move waiting for
	// k3 there, as above.
	tested := func(t *testing.T) (*pgxpool.Pool, *Engine, func(string, intake.Fact) intake.Result) {
		t.Helper()
		pool := migratedPool(t)
		engine := returnEngine()
		engine.cfg.TestingLeavesCI = false
		root := stepRoot(t, pool, phase.Testing)
		seedTasks(t, pool, root.Key, root.Generation, planTask{id: "a", steps: []string{"implementer", "tester", "reviewer"},
			agents: []claim.Agent{"implementer", "tester", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)})
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: statesRepo, Number: 42,
			Branch: claim.IssueBranch(root.Key), HeadSHA: headTested, Failing: []string{}})
		apply := applyFacts(t, pool, engine)
		applyStates(t, pool, engine, key, statesRepo, headTested, 1, ofSet(inCI(stateOf("k3", "no", "no_result"), "not_completed"), "k3"))
		applyStates(t, pool, engine, key, otherRepo, headTested, 2, ofSet(inCI(passOf("k3", "ci"), "success"), "k3"))
		fact := completedBy(t, key, claim.RoleTester, "tester", "a", "")
		fact.Commit, fact.StatesSerial, fact.Summary = headTested, new(int64(2)), "Tested a."
		mustTake(t, "the completion of a's tester", apply("a-tested", fact))
		stands(t, pool, engine, 2, nil, waiting)
		return pool, engine, apply
	}
	// at fails unless number of repo stands open at head, linked by key and no task's, so a fact of
	// it reached the pull request it names.
	at := func(t *testing.T, pool *pgxpool.Pool, repo string, number int, head string) {
		t.Helper()
		if pr := storedPullRequest(t, pool, repo, number); pr == nil || pr.State != record.PullRequestOpen || pr.HeadSHA != head || !pr.Linked || pr.Task != "" {
			t.Fatalf("premise: %s#%d is %+v, want it open at %s, linked by %s and no task's", repo, number, pr, head, key)
		}
	}
	// link records key's link to number of repo, a link the daemon took, and the row of that pull
	// request, open on linkedBranch at linkedHead with GitHub's clock at stepClock.
	link := func(t *testing.T, pool *pgxpool.Pool, repo string, number int) {
		t.Helper()
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().ReplacePullRequestLinks(t.Context(), tx, key, []record.PullRequestLink{{Repo: repo, Number: number}})
		})
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: repo, Number: number, Branch: linkedBranch, Base: "main",
			HeadSHA: linkedHead, HeadUpdatedAt: stepClock, Failing: []string{}})
		at(t, pool, repo, number, linkedHead)
	}
	// read applies a GitHub read of number of statesRepo at head, answered a second after the
	// tester's completion, which the engine's clock took.
	read := func(t *testing.T, engine *Engine, apply func(string, intake.Fact) intake.Result, number int, head string) {
		t.Helper()
		mustTake(t, fmt.Sprintf("the read of #%d at %s", number, head), apply(fmt.Sprintf("read-%d-%s", number, head), intake.PullRequestMergeability{
			Repo: statesRepo, Number: number, HeadSHA: head, Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
			ReadAt: engine.now().Add(time.Second)}))
	}
	// owed fails unless the outbox holds want reads of a pull request after the tester's completion.
	owed := func(t *testing.T, pool *pgxpool.Pool, want int) {
		t.Helper()
		if got := len(issueOutboxOf(t, pool, key, string(record.OutboxKindTestingHeadRead))); got != want {
			t.Fatalf("the outbox holds %d reads of a pull request after the completion, want %d", got, want)
		}
	}

	t.Run("a push to a linked pull request of the same repository moves nothing", func(t *testing.T) {
		pool, engine, apply := tested(t)
		link(t, pool, statesRepo, 43)

		mustTake(t, "the synchronize of the linked #43", apply("linked-synchronized", intake.PullRequestSynchronized{
			Repo: statesRepo, Number: 43, Branch: linkedBranch, Before: linkedHead, HeadSHA: linkedMoved}))
		at(t, pool, statesRepo, 43, linkedMoved)
		stands(t, pool, engine, 2, nil, waiting)
		read(t, engine, apply, 43, linkedMoved)
		stands(t, pool, engine, 2, nil, waiting)
		owed(t, pool, 0)
	})

	t.Run("a push to a linked pull request of another repository moves nothing", func(t *testing.T) {
		pool, engine, apply := tested(t)
		link(t, pool, otherRepo, 7)

		mustTake(t, "the synchronize of the linked acme/widgets#7", apply("linked-synchronized", intake.PullRequestSynchronized{
			Repo: otherRepo, Number: 7, Branch: linkedBranch, Before: linkedHead, HeadSHA: linkedMoved}))
		at(t, pool, otherRepo, 7, linkedMoved)
		stands(t, pool, engine, 2, nil, waiting)
	})

	t.Run("a reopen of a linked pull request at another head moves nothing", func(t *testing.T) {
		pool, engine, apply := tested(t)
		link(t, pool, statesRepo, 43)

		mustTake(t, "the close of the linked #43", apply("linked-closed", intake.PullRequestClosed{Repo: statesRepo, Number: 43, HeadSHA: linkedHead}))
		mustTake(t, "the reopen of the linked #43 at another head", apply("linked-reopened", intake.PullRequestOpened{Repo: statesRepo, Number: 43,
			Branch: linkedBranch, Base: "main", HeadSHA: linkedMoved, UpdatedAt: stepClock.Add(time.Minute), Reopened: true}))
		at(t, pool, statesRepo, 43, linkedMoved)
		stands(t, pool, engine, 2, nil, waiting)
		read(t, engine, apply, 43, linkedMoved)
		stands(t, pool, engine, 2, nil, waiting)
		owed(t, pool, 0)
	})

	t.Run("a push to its own pull request decides the move again", func(t *testing.T) {
		pool, engine, apply := tested(t)

		mustTake(t, "the synchronize of a's own #42", apply("own-synchronized", intake.PullRequestSynchronized{
			Repo: statesRepo, Number: 42, Branch: claim.IssueBranch(key), Before: headTested, HeadSHA: ownMoved}))
		stands(t, pool, engine, 2, nil, waiting)
		owed(t, pool, 1)
		read(t, engine, apply, 42, ownMoved)
		k3 := failingOf("k3", "no", "no_result")
		k3.MovedTo = ownMoved
		starts := stands(t, pool, engine, 1, []string{"implementer of a"}, waiting, record.Notice{Kind: "phase-finished", Role: claim.RoleTester,
			Phase: phase.Testing, Summary: "Tested a.", Head: headTested, Failing: []record.FailingCheck{k3}})
		if task := starts[0].Task; !carriesWord(task, "k3") || !strings.Contains(task, headTested) || !strings.Contains(task, ownMoved) {
			t.Fatalf("a's implementer's task %q does not name k3, a's tested head %s and its new head %s", task, headTested, ownMoved)
		}
	})
}
