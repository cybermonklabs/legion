package workflow

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const (
	ownTaskHeadA = "head-a"
	ownTaskHeadB = "head-b"
)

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

func twoAgentTasks(t *testing.T, pool *pgxpool.Pool, at phase.Phase, bAgents []claim.Agent) *Engine {
	t.Helper()
	root := stepRoot(t, pool, at)
	place := map[phase.Phase]int{phase.Implementing: 1, phase.Testing: 2, phase.Reviewing: 3}[at]
	steps := []string{"implementer", "tester", "reviewer"}
	aAgents := []claim.Agent{"impl-a", "test-a", "rev-a"}
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: steps, agents: aAgents, state: record.TaskWaiting},
		planTask{id: "b", steps: steps, agents: bAgents, state: record.TaskWaiting},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		for _, task := range []string{"a", "b"} {
			if _, err := records.AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, task)); err != nil {
				return err
			}
			if err := records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, task), stepPlace(place), record.TaskRunning); err != nil {
				return err
			}
		}
		return nil
	})
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}
	for i := range place {
		seedRunAt(t, pool, root.Key, 1, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: i + 1},
			agentClaim(t, root.Key, bAgents[i]), record.RunEntry{Entry: 1}, stepClock.Add(time.Duration(2*i)*time.Second), i+1 == place)
		seedRunAt(t, pool, root.Key, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: i + 1},
			agentClaim(t, root.Key, aAgents[i]), record.RunEntry{Entry: 2}, stepClock.Add(time.Duration(2*i+1)*time.Second), i+1 == place)
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: roles[i], StepTask: "b", StepPlace: i + 1})
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: roles[i], StepTask: "a", StepPlace: i + 1})
	}
	for _, row := range []struct {
		number       int
		branch, head string
	}{{42, claim.IssueBranch(root.Key), ownTaskHeadA}, {45, "legion/LEGION-208.b", ownTaskHeadB}} {
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: row.number, Branch: row.branch,
			Base: "main", HeadSHA: row.head, ConflictingHead: row.head, Failing: []string{}})
	}
	standAsRows(t, pool, root.Key)
	return returnEngine()
}

func onTaskB(t *testing.T, pool *pgxpool.Pool, engine *Engine, act func(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error) {
	t.Helper()
	onTask(t, pool, engine, "LEGION-208", "b", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		pr, err := engine.store.PullRequestOfTask(ctx, tx, s.taskID)
		if err != nil {
			return err
		}
		return act(ctx, tx, s, pr)
	})
}

func TestTheConflictNoticeOfATasksPullRequestReachesItsOwnAgent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := twoAgentTasks(t, pool, phase.Testing, []claim.Agent{"impl-b", "test-b", "rev-b"})

	applyRefusingNothing(t, pool, engine, intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 45, Base: "main", HeadSHA: ownTaskHeadB,
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty})

	testB := agentClaim(t, "LEGION-208", "test-b")
	b := ownTaskPullRequest(t, pool, "b")
	notice := record.ConflictDelivery{Generation: 1, Phase: phase.Testing, Repo: "sjawhar/legion", Number: 45, Head: ownTaskHeadB}
	want := []record.RoleMessage{{Role: string(testB), Body: record.ConflictNotice(&b), Conflict: &notice}}
	var got []record.RoleMessage
	for _, row := range queuedRows(t, pool) {
		if msg, ok := row.payload.(record.RoleMessage); ok && row.issue == "LEGION-208" {
			got = append(got, msg)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the confirmed conflict of b's #45 told %+v, want %+v: b's tester test-b", got, want)
	}
	if got := b.ConflictNotice; got == nil || got.Owner != testB || got.Phase != phase.Testing || got.Head != ownTaskHeadB || got.Generation != 1 {
		t.Errorf("b's #45 holds the notice %+v, want one of %s in testing owned by b's tester %s", got, ownTaskHeadB, testB)
	}
	if got := ownTaskPullRequest(t, pool, "a").ConflictNotice; got != nil {
		t.Errorf("a's #42 holds the notice %+v, want none: the conflict read is b's", got)
	}
}

func TestWaitingOnChildrenEndsTheStepOfItsOwnAgent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := twoAgentTasks(t, pool, phase.Testing, []claim.Agent{"k", "k", "rev-b"})
	k := agentClaim(t, "LEGION-208", "k")

	onTaskB(t, pool, engine, func(ctx context.Context, tx pgx.Tx, s TaskScope, _ *record.PullRequest) error {
		ended, err := engine.taskWorkerOf(ctx, tx, s, claim.RoleTester)
		if err != nil {
			return err
		}
		if ended != k {
			t.Errorf("the claim of b's tester step is %q, want k's %q", ended, k)
		}
		return engine.awaitChildren(ctx, tx, s, s.at(), childrenHold{Start: phase.Testing, Task: "Test b.", Cause: "the admission pass stopped the tester's testing phase",
			Open: []record.OpenChild{{Key: "LEGION-209", Status: "todo"}}, Ended: claim.RoleTester, EndedClaim: ended})
	})

	if ended := cwPhaseEnded(t, pool, "LEGION-208"); len(ended) != 1 || ended[0].Role != claim.RoleTester || ended[0].Claim != k {
		t.Errorf("the wait's phase-ended messages are %+v, want one to the tester in a row naming k", ended)
	}
}

func TestUpdatingAConflictingHeadChangesOnlyItsTasksPullRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := twoAgentTasks(t, pool, phase.Testing, []claim.Agent{"impl-b", "test-b", "rev-b"})
	before := ownTaskPullRequest(t, pool, "a")
	const landed = "head-b2"

	applyRefusingNothing(t, pool, engine, intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 45, Branch: "legion/LEGION-208.b",
		Base: "main", HeadSHA: landed, Before: ownTaskHeadB, Sender: "legion-implementer[bot]"})

	if pr := ownTaskPullRequest(t, pool, "b"); pr.HeadSHA != landed || pr.ConflictingHead != "" {
		t.Errorf("b's #45 is at %s and conflict is %q, want %s with no recorded conflict", pr.HeadSHA, pr.ConflictingHead, landed)
	}
	if got := ownTaskPullRequest(t, pool, "a"); !reflect.DeepEqual(got, before) {
		t.Errorf("a's #42 changed from %+v to %+v", before, got)
	}
}

func TestTheTaskOfAnAgentThatRunsNoStepIsTheTaskThePlanNamesItFor(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := twoAgentTasks(t, pool, phase.Testing, []claim.Agent{"impl-b", "test-b", "rev-b"})

	for _, tc := range []struct {
		agent claim.Agent
		want  string
	}{{"impl-b", "b"}, {"impl-a", "a"}} {
		var task string
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			issue, err := engine.store.Issue(ctx, tx, "LEGION-208")
			if err != nil {
				return err
			}
			run, ran, err := claimRun(ctx, engine.store, tx, *issue, agentClaim(t, issue.Key, tc.agent))
			if err != nil {
				return err
			}
			if ran && run.Mark == record.RunOpen {
				t.Errorf("%s works the open run %+v, want no running step", tc.agent, run)
			}
			stored, err := engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
			if err != nil {
				return err
			}
			task, err = agentTask(ctx, engine.store, tx, *issue, stored, claim.RoleImplementer, agentClaim(t, issue.Key, tc.agent))
			return err
		})
		if task != tc.want {
			t.Errorf("the task of %s = %q, want %q", tc.agent, task, tc.want)
		}
	}
}
