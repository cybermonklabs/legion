package workflow

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The testing move runs for each task of a plan on the head that task's tester tested, as R1 and
// R8 read under the base's per-task design:
// dispatch://INFRA-7217/comment/387fedc5-e2f7-4d60-b9d0-6ff1eca83afc.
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
//     and decides no move, so a decision of b's move again would send b back too. The synchronize of
//     a's pull request to a new head sends a back to its implementer's step naming k3, a's tested
//     head and its new head (R8), and leaves b at its tester's step with its one wait and no start.
//   - A state at one task's head never counts for the other: each move waits for k1, held in each
//     head's set with no state. k1 passing at a's head moves a on and leaves b waiting, with no start.
//
// The faults it catches, each in its own part: a state event that decides only the first task in
// testing (its control: redecideTesting returns once it has decided one task, so b stays at its
// tester's step in the first part); a head move that decides every task in testing (its control:
// pullRequestSynchronized calls redecideTesting on the issue in place of redecideTestingOn on the
// pull request's task, so b goes back in the second part); and a move that reads the states at
// another task's head (its control: decideTesting reads the first task's tested head for every
// task, so b moves on in the third part and in the first, and in the second goes back at its own
// completion, which reads the CI wait at a's head while b's pull request stands at b's).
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
