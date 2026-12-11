package workflow

// A merge forward is asked, held, asked again, named and dropped on the pull request of the task
// it acts for, never on the pull request of the task that merges: the move of a task's step reads
// the task of the step that enters (mergeForwardOnEntry), and a move into implementing drops
// that task's ask alone; the hold of a worker sent its work again, the ask again at a launch and
// the clause of a failed claim's notice read the task whose running step the role's agent holds
// (holdSentWorker, askAgain, owedAskClause); and a leave of the issue drops the ask of each task's
// pull request (clearMergeForward).

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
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
// b's implementer-2 and tester-2, a's implementer and tester. a took the issue's own branch, whose pull
// request is #42 at ownTaskHeadA, and b legion/LEGION-208.b, whose pull request is #45 at
// ownTaskHeadB: each is open, its head confirmed conflicting with main, and its record holds ask, made
// of its own head. The phases row of each step of b up to at names b's agent of it, and each such
// step ran under that agent's claim, its start raising the role's entry 1 on its run (b's
// entries), the step at at open and the earlier one ended. It answers the engine the test drives,
// returnEngine; each agent is named on its plan step (seedTasks).
func ownTaskIssue(t *testing.T, pool *pgxpool.Pool, at phase.Phase, ask record.MergeForward) *Engine {
	t.Helper()
	root := stepRoot(t, pool, at)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester"}, needs: []string{"b"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer-2", "tester-2"}, state: record.TaskWaiting})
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
		return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "b"), stepPlace(step), record.TaskRunning)
	})
	for i, agent := range []claim.Agent{"implementer-2", "tester-2"}[:step] {
		role := []claim.Role{claim.RoleImplementer, claim.RoleTester}[i]
		place := record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: i + 1}
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: role, Claim: agentClaim(t, root.Key, agent), StepTask: "b", StepPlace: i + 1})
		seedRunAt(t, pool, root.Key, root.Generation, place, agentClaim(t, root.Key, agent), record.RunEntry{Entry: 1}, stepClock, i+1 == step)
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
	standAsRows(t, pool, root.Key)
	return returnEngine()
}

// ownTaskAsk is the implementer's ask of the merge forward of a head, made in at for a check the
// base requires that is not green, not landed: ownTaskIssue sets its head on each pull request.
func ownTaskAsk(at phase.Phase) record.MergeForward {
	return record.MergeForward{Base: "main", Role: claim.RoleImplementer, Phase: at, Own: at == phase.Implementing, Why: record.ConflictCheckNotGreen, AskedAt: ownTaskAskedAt}
}

// ownTaskPullRequest is the pull request of task of LEGION-208 as the record holds it.
func ownTaskPullRequest(t *testing.T, pool *pgxpool.Pool, task string) record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		records := record.NewStore()
		pr, err = records.PullRequestOfTask(t.Context(), tx, storedTaskID(t, tx, records, "LEGION-208", 1, task))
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
	if at := issuePhase(t, pool); at != phase.Testing {
		t.Fatalf("the issue before its leave stands in %s, want testing", at)
	}
	for _, task := range []string{"a", "b"} {
		pr := ownTaskPullRequest(t, pool, task)
		pr.ForwardRead = &record.ForwardRead{ForwardMergeRead: record.ForwardMergeRead{ID: "obs-" + task, Generation: 1, Task: task,
			Repo: pr.Repo, Number: pr.Number, BaseBranch: pr.Base, Head: pr.HeadSHA}}
		seedPR(t, pool, pr)
	}

	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, "LEGION-208")
		if err != nil {
			return err
		}
		return engine.leave(ctx, tx, *issue, "backlog", "a test")
	})

	for _, task := range []string{"a", "b"} {
		pr := ownTaskPullRequest(t, pool, task)
		if pr.MergeForward != nil || pr.ForwardRead != nil {
			t.Errorf("task %s's pull request after the leave holds ask %+v and read %+v, want neither", task, pr.MergeForward, pr.ForwardRead)
		}
	}
}
