package workflow

// A merge forward is asked, held, asked again, named and dropped on the pull request of the task it
// acts for, never on the pull request of the task that merges (R8 of dispatch://INFRA-6524): the move
// of a task's step reads the task of the step that enters (mergeForwardOnEntry), and a move into
// implementing drops that task's ask alone; the hold of a worker sent its work again, the ask again
// at a launch and the clause of a failed claim's notice read the task whose running step the role's
// agent holds (holdSentWorker, askAgain, owedAskClause); and a leave of the issue drops the ask of
// each task's pull request (clearMergeForward).

import (
	"context"
	"encoding/json"
	"reflect"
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

// The heads of ownTaskIssue's two pull requests: a's #42 and b's #45, each confirmed conflicting
// with main.
const (
	ownTaskHeadA = "head-a"
	ownTaskHeadB = "head-b"
)

// ownTaskAskedAt is when the asks ownTaskIssue seeds were made.
var ownTaskAskedAt = time.Date(2026, 11, 17, 0, 30, 0, 0, time.UTC)

// ownTaskIssue seeds LEGION-208 standing in at, implementing or testing, at generation 1, whose plan
// holds task b, `implementer tester`, running at the step of at, and task a, `implementer tester`,
// which needs b and waits, so a is the task that merges and b is not. Each step is its own agent's:
// b's implementer-2 and test-c, a's implementer and tester. a took the issue's own branch, whose pull
// request is #42 at ownTaskHeadA, and b legion/LEGION-208.b, whose pull request is #45 at
// ownTaskHeadB: each is open, its head confirmed conflicting with main, and its record holds ask, made
// of its own head. The phases row of each step of b up to at names b's agent of it, as b's entries
// wrote them. It answers the engine the test drives, under a deployment that defines b's agents
// (definingAgents).
func ownTaskIssue(t *testing.T, pool *pgxpool.Pool, at phase.Phase, ask record.MergeForward) *Engine {
	t.Helper()
	root := stepRoot(t, pool, at)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester"}, needs: []string{"b"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer-2", "test-c"}, state: record.TaskWaiting})
	step := 1
	if at == phase.Testing {
		step = 2
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		for _, task := range []string{"a", "b"} {
			if _, err := records.AssignTaskBranch(t.Context(), tx, root.Key, root.Generation, task); err != nil {
				return err
			}
		}
		return records.MoveTask(t.Context(), tx, root.Key, root.Generation, "b", stepPlace(step), record.TaskRunning)
	})
	for i, agent := range []claim.Agent{"implementer-2", "test-c"}[:step] {
		role := []claim.Role{claim.RoleImplementer, claim.RoleTester}[i]
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: role, Claim: agentClaim(t, root.Key, agent), StepTask: "b", StepPlace: i + 1, Entry: 1})
	}
	for _, row := range []struct {
		number       int
		branch, head string
	}{{42, claim.IssueBranch(root.Key), ownTaskHeadA}, {45, "legion/LEGION-208.b", ownTaskHeadB}} {
		asked := ask
		asked.Head = row.head
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: row.number, Branch: row.branch,
			Base: "main", HeadSHA: row.head, ConflictingHead: row.head, Failing: []string{}, MergeForward: &asked})
	}
	return definingAgents(returnEngine())
}

// ownTaskAsk is the implementer's ask of the merge forward of a head, made in at for a check the
// base requires that is not green, not landed: ownTaskIssue sets its head on each pull request.
func ownTaskAsk(at phase.Phase) record.MergeForward {
	return record.MergeForward{Base: "main", Role: claim.RoleImplementer, Phase: at, Why: record.ConflictCheckNotGreen, AskedAt: ownTaskAskedAt}
}

// ownTaskMessage is the merge-forward message of step to role about b's #45 at ownTaskHeadB, naming
// testing, on the claim of agent, b's agent of role.
func ownTaskMessage(t *testing.T, role claim.Role, agent claim.Agent, step record.MergeForwardStep) record.MergeForwardMessage {
	t.Helper()
	return record.MergeForwardMessage{Role: role, Claim: agentClaim(t, "LEGION-208", agent), Step: step, Head: ownTaskHeadB, Base: "main",
		Phase: phase.Testing, PullRequest: 45, Why: record.ConflictCheckNotGreen}
}

// ownTaskPullRequest is the pull request of task of LEGION-208 as the record holds it.
func ownTaskPullRequest(t *testing.T, pool *pgxpool.Pool, task string) record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		pr, err = record.NewStore().PullRequestOfTask(t.Context(), tx, "LEGION-208", task)
		return err
	})
	if pr == nil {
		t.Fatalf("task %s of LEGION-208 has no pull request recorded", task)
	}
	return *pr
}

// assertMergingTaskAsSeeded fails unless the record's ask on a's #42 stands as ownTaskIssue seeded
// it: ask, made of ownTaskHeadA.
func assertMergingTaskAsSeeded(t *testing.T, pool *pgxpool.Pool, ask record.MergeForward) {
	t.Helper()
	ask.Head = ownTaskHeadA
	want, err := json.Marshal(ask)
	if err != nil {
		t.Fatalf("encode a's ask: %v", err)
	}
	got := ownTaskPullRequest(t, pool, "a").MergeForward
	if got == nil {
		t.Fatalf("a's #42 holds no ask, want %s as seeded", want)
	}
	if encoded, err := json.Marshal(*got); err != nil || string(encoded) != string(want) {
		t.Fatalf("a's #42 holds the ask %s (%v), want %s as seeded", encoded, err, want)
	}
}

// Tasks a, which merges, and b, which does not, of LEGION-208 each have a pull request whose head
// conflicts with main and whose record holds an ask of the merge forward of that head (ownTaskIssue).
// Each row acts for b, and asks, holds, names or drops b's ask on b's #45 alone, leaving a's #42 as
// it was:
//   - b's step enters testing at its head while the ask of implementing stands (mergeForwardOnEntry):
//     b's implementer-2 is asked again for b's head and b's tester test-c is held, each naming #45,
//     and b's record holds the ask made in testing;
//   - the ready of test-c, b's held worker, holds it again for b's head (holdSentWorker);
//   - the ready of implementer-2's launch 2, which owes the ask made in testing while b stands at
//     its tester's step, asks it again for b's head at that launch (askAgain);
//   - the failure of implementer-2's claim names the merge of b's head as owed to it, and test-c as
//     held for it (owedAskClause);
//   - b's tester's fail moves b back into implementing, which drops b's ask alone
//     (mergeForwardOnEntry).
//
// The fault it catches is a reader of the pull request of the task that merges (its control: each
// of the five readers reads a's #42, so each row asks, holds, names or drops a's ask of a's head, and
// a's record changes where a row writes it).
func TestAConflictOfATaskThatDoesNotMergeIsAskedForItsOwnPullRequest(t *testing.T) {
	t.Parallel()

	t.Run("b's step enters testing", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		ask := ownTaskAsk(phase.Implementing)
		engine := ownTaskIssue(t, pool, phase.Implementing, ask)

		taskMoves(t, pool, engine, "LEGION-208", "b", TriggerImplementationReady, "")

		want := []record.MergeForwardMessage{ownTaskMessage(t, claim.RoleImplementer, "implementer-2", record.MergeForwardAsk),
			ownTaskMessage(t, claim.RoleTester, "test-c", record.MergeForwardHold)}
		if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
			t.Fatalf("after b's move into testing the merge-forward messages are %+v, want %+v", got, want)
		}
		if mf := ownTaskPullRequest(t, pool, "b").MergeForward; mf == nil || mf.Head != ownTaskHeadB || mf.Asked() != claim.RoleImplementer ||
			mf.Phase != phase.Testing || mf.Landed != "" {
			t.Fatalf("b's #45 holds the ask %+v, want the implementer's ask of %s made in testing", mf, ownTaskHeadB)
		}
		assertMergingTaskAsSeeded(t, pool, ask)
	})

	t.Run("the hold of b's sent worker", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		ask := ownTaskAsk(phase.Testing)
		engine := ownTaskIssue(t, pool, phase.Testing, ask)

		applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleTester, Claim: agentClaim(t, "LEGION-208", "test-c"), Launch: 1})

		want := []record.MergeForwardMessage{ownTaskMessage(t, claim.RoleTester, "test-c", record.MergeForwardHold)}
		if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
			t.Fatalf("after test-c's ready the merge-forward messages are %+v, want %+v", got, want)
		}
		assertMergingTaskAsSeeded(t, pool, ask)
	})

	t.Run("the ask again at b's agent's launch", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		ask := ownTaskAsk(phase.Testing)
		engine := ownTaskIssue(t, pool, phase.Testing, ask)

		applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleImplementer,
			Claim: agentClaim(t, "LEGION-208", "implementer-2"), Launch: 2})

		want := []record.MergeForwardMessage{sentAgain(ownTaskMessage(t, claim.RoleImplementer, "implementer-2", record.MergeForwardAsk), 2)}
		if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
			t.Fatalf("after implementer-2's ready of launch 2 the merge-forward messages are %+v, want %+v", got, want)
		}
		assertMergingTaskAsSeeded(t, pool, ask)
	})

	t.Run("the owed-ask clause of b's agent's failed claim", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		ask := ownTaskAsk(phase.Testing)
		engine := ownTaskIssue(t, pool, phase.Testing, ask)

		applyRefusingNothing(t, pool, engine, failedClaimOf(t, "LEGION-208", claim.RoleImplementer, "implementer-2"))

		owed := ". The merge of main forward onto head " + ownTaskHeadB + " is owed to the implementer, and its ask is sent again " +
			"when the implementer starts again; the tester is held for it"
		died := noticesOfKind(t, pool, "LEGION-208", "worker-died")
		if len(died) != 1 || !strings.HasSuffix(died[0].Reason, owed) {
			t.Fatalf("the worker-died notices of LEGION-208 are %+v, want one ending %q", died, owed)
		}
		assertMergingTaskAsSeeded(t, pool, ask)
	})

	t.Run("b's move back into implementing", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		ask := ownTaskAsk(phase.Testing)
		engine := ownTaskIssue(t, pool, phase.Testing, ask)

		taskMoves(t, pool, engine, "LEGION-208", "b", TriggerTesterFailed, "the widget breaks")

		assertTask(t, tasksOf(t, pool, engine, "LEGION-208"), "b", record.TaskRunning, stepPlace(1))
		if mf := ownTaskPullRequest(t, pool, "b").MergeForward; mf != nil {
			t.Fatalf("b's #45 after b's move into implementing holds the ask %+v, want none", mf)
		}
		assertMergingTaskAsSeeded(t, pool, ask)
	})
}

// A leave of an issue drops the merge forward of the pull request of each of its tasks: tasks a,
// which merges, and b, which does not, of LEGION-208 each have a pull request whose record holds an
// ask of the merge forward of its head that stands, owed in testing, where b stands (ownTaskIssue).
// The issue moves to the backlog, and the record of neither pull request holds an ask after it.
//
// The fault it catches is a clear of the issue's one pull request (its control: clearMergeForward
// writes the pull request on the issue's own branch alone, a's #42, and b's ask stands).
func TestALeaveClearsTheMergeForwardOfEachTasksPullRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := ownTaskIssue(t, pool, phase.Testing, ownTaskAsk(phase.Testing))

	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, "LEGION-208")
		if err != nil {
			return err
		}
		return engine.leave(ctx, tx, *issue, "backlog")
	})

	for _, task := range []string{"a", "b"} {
		if mf := ownTaskPullRequest(t, pool, task).MergeForward; mf != nil {
			t.Errorf("task %s's pull request after the leave holds the ask %+v, want none", task, mf)
		}
	}
}
