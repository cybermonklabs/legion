package workflow

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// twoReviewerClaims seeds LEGION-208 in reviewing with tasks a and b each at its reviewer step,
// each on its own branch with its own pull request, and c, which needs both, waiting: a's step
// runs on the reviewer's own claim and b's on its second agent's, reviewer-2
// (record.PlanStep.RunsAsAgent), and b stands in state b. a's reviewer row stands at the higher
// entry and names no claim, so the reviewer's row now across the issue (record.WorkerClaim) is
// a's, the role's own token, while b's own row names reviewer-2. It answers the pool, the engine,
// the reviewer's own claim and reviewer-2's.
func twoReviewerClaims(t *testing.T, b record.TaskState) (*pgxpool.Pool, *Engine, claim.Token, claim.Token) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	steps := []string{"implementer", "reviewer"}
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: steps, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "b", steps: steps, agents: []claim.Agent{"implementer-2", "reviewer-2"}, state: b, place: stepPlace(2)},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	for _, task := range []struct {
		id, head string
		number   int
	}{{"a", "head-a", 44}, {"b", "head-b", 45}} {
		own := "legion/LEGION-208." + task.id
		seedTaskBranch(t, pool, root.Key, task.id, own)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: task.number,
			Branch: own, HeadSHA: task.head, Failing: []string{}})
	}
	first, second := agentClaim(t, root.Key, "reviewer"), agentClaim(t, root.Key, "reviewer-2")
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, StepTask: "a", StepPlace: 2, Entry: 5})
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, Claim: second, StepTask: "b", StepPlace: 2, Entry: 3})
	return pool, engine, first, second
}

// A failure or a retry that names a claim is of the task whose step that claim runs, and is held to
// the worker of that task's step. Tasks a and b of LEGION-208 each stand at a reviewer step, a's on
// the reviewer's own claim and b's on reviewer-2's, and a's reviewer row stands at the higher entry
// (twoReviewerClaims). The failure of reviewer-2 holds b and leaves a running (Engine.claimFailed:
// scopeOfRole goes from the claim to its step, record.Issue.StepOfClaimAgent, and claimWorksOn holds
// the claim to the worker of b's step, ScopeWorker). The owner's retry of held b naming reviewer-2
// is taken, and one naming the reviewer's own claim for b is refused PHASE_NOT_RESTARTED, since the
// worker of b's step is reviewer-2 (stepMovedRefusal over ScopeWorker).
//
// The faults it catches are a failure read on the role's first running step (its control:
// scopeOfRole without its read of the claim's step, under which the failure is read on a, whose
// worker is not reviewer-2, and nothing is held), a failure held to the role's row now across the
// issue (its control: claimWorksOn reading record.WorkerClaim, the reviewer's own claim off a's
// row, under which nothing is held), and a retry held to the same (its control: stepMovedRefusal
// reading record.WorkerClaim, under which the retry of reviewer-2 is refused and the retry naming
// the reviewer's own claim is taken).
func TestAFailureOrARetryNamingAClaimIsOfThatClaimsTask(t *testing.T) {
	t.Parallel()
	t.Run("the failure of the second claim", func(t *testing.T) {
		t.Parallel()
		pool, engine, _, second := twoReviewerClaims(t, record.TaskRunning)
		failed := failedClaim("LEGION-208", claim.RoleReviewer)
		failed.Claim = second
		if result := applyFacts(t, pool, engine)("reviewer-2-failed", failed); result.Refusal != nil || result.Unspent {
			t.Fatalf("the failure of %s = %+v (refusal %+v), want it spent with no refusal", second, result, result.Refusal)
		}
		tasks := tasksOf(t, pool, engine, "LEGION-208")
		assertTask(t, tasks, "b", record.TaskHeld, stepPlace(2))
		assertTask(t, tasks, "a", record.TaskRunning, stepPlace(2))
	})
	retry := func(t *testing.T, asked func(first, second claim.Token) claim.Token) (claim.Token, intake.Result, map[string]record.PlanTask) {
		t.Helper()
		pool, engine, first, second := twoReviewerClaims(t, record.TaskHeld)
		named := asked(first, second)
		result := applyFacts(t, pool, engine)("retry-b", intake.RetryOrEscalate{Issue: "LEGION-208", Decision: intake.RetryDecision, Task: "b",
			Claim: named, Reason: "try b again"})
		return named, result, tasksOf(t, pool, engine, "LEGION-208")
	}
	t.Run("a retry of the second claim", func(t *testing.T) {
		t.Parallel()
		named, result, tasks := retry(t, func(_, second claim.Token) claim.Token { return second })
		if result.Refusal != nil {
			t.Fatalf("the retry of b naming %s = %+v, want it taken: that claim works b's step", named, result.Refusal)
		}
		assertTask(t, tasks, "b", record.TaskRunning, stepPlace(2))
	})
	t.Run("a retry naming the first claim for the second task", func(t *testing.T) {
		t.Parallel()
		named, result, tasks := retry(t, func(first, _ claim.Token) claim.Token { return first })
		if result.Refusal == nil || result.Refusal.Code != "PHASE_NOT_RESTARTED" {
			t.Fatalf("the retry of b naming %s = %+v, want PHASE_NOT_RESTARTED: reviewer-2 works b's step", named, result.Refusal)
		}
		assertTask(t, tasks, "b", record.TaskHeld, stepPlace(2))
	})
}

// The worker of a task's step is one claim before that step's own row stands, for each reader of
// it: the step-worker fence of a completion and a move back (stepRowOn, then stepWorkerOf, over
// record.StepWorkerAt), the start (ScopeWorker, which Engine.started names through
// scopeWorkerNamed) and the holder of the step's design news (record.PhaseHolder) each name the
// claim the step's entry will name (record.PlaceClaim, entryClaim's rule). Task a of LEGION-208,
// `implementer reviewer implementer` with the last step's agent implementer-2, stands at that third
// step before its entry, in a second issue at its retro, which the agent of its last step of the
// type implementation runs, before the retro's entry, and in a third at that third step after a
// new generation, whose clear left each role one row of no step, the claim it named kept
// (ClearGeneration): in the first two the implementer's row there does not stand yet
// (record.NoRowOfTheStep), in the third its row of no step stands for it (record.RowOfNoStep), and
// all three name `…-implementer-2`.
//
// The faults it catches are a reader of the worker that takes the role's row now across the issue
// before the step's row stands (its control: ScopeWorker's, or PhaseHolder's, old fallback to
// record.WorkerClaim, under which the third step's start or news holder names the implementer's own
// claim off the first step's row), a fence that reads the role's own token at the retro (its
// control: record.StepWorkerAt reading only the plan step at a step's place, under which the
// retro's fence and news holder name the implementer's own claim), and a row of no step taken as
// the step's own row (its control: record.StepWorkerAt reading the claim of a row of no step,
// under which the cleared row's fence, start and news holder name the implementer's own claim).
func TestTheWorkerOfAStepIsOneClaimBeforeItsRowStands(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	steps := []string{"implementer", "reviewer", "implementer"}
	agents := []claim.Agent{"implementer", "reviewer", "implementer-2"}
	second := func(t *testing.T) claim.Token { return agentClaim(t, key, "implementer-2") }
	for _, tc := range []struct {
		name  string
		at    phase.Phase
		place record.TaskPlace
		rows  func(t *testing.T) []record.PhaseRow
		found record.RowFound
	}{
		{name: "a numbered agent's step before its entry", at: phase.Implementing, place: stepPlace(3),
			rows: func(*testing.T) []record.PhaseRow {
				return []record.PhaseRow{
					{Issue: key, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1, Entry: 1},
					{Issue: key, Role: claim.RoleReviewer, StepTask: "a", StepPlace: 2, Entry: 2},
				}
			}, found: record.NoRowOfTheStep},
		{name: "the retro after a numbered agent's step", at: phase.Retro, place: record.TaskPlace{Kind: record.PlaceRetro},
			rows: func(t *testing.T) []record.PhaseRow {
				return []record.PhaseRow{
					{Issue: key, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1, Entry: 1},
					{Issue: key, Role: claim.RoleReviewer, StepTask: "a", StepPlace: 2, Entry: 2},
					{Issue: key, Role: claim.RoleImplementer, Claim: second(t), StepTask: "a", StepPlace: 3, Entry: 3},
				}
			}, found: record.NoRowOfTheStep},
		{name: "a numbered agent's step after a new generation", at: phase.Implementing, place: stepPlace(3),
			rows: func(t *testing.T) []record.PhaseRow {
				return []record.PhaseRow{
					{Issue: key, Role: claim.RoleImplementer, Claim: agentClaim(t, key, "implementer"), Entry: 1},
					{Issue: key, Role: claim.RoleReviewer, Entry: 2},
				}
			}, found: record.RowOfNoStep},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, tc.at)
			seedTasks(t, pool, root.Key, root.Generation, planTask{id: "a", steps: steps, agents: agents, state: record.TaskRunning, place: tc.place})
			for _, row := range tc.rows(t) {
				seedPhase(t, pool, row)
			}
			want := second(t)
			onTask(t, pool, engine, key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				row, place, found, err := engine.stepRowOn(ctx, tx, s.issue, s.walk, claim.RoleImplementer)
				if err != nil {
					return err
				}
				if found != tc.found {
					return fmt.Errorf("the implementer's row where a stands = %+v (found %d), want found %d: the case's premise", row, found, tc.found)
				}
				fence, err := stepWorkerOf(s.issue, s.walk, claim.RoleImplementer, row, place, found)
				if err != nil {
					return err
				}
				rows, err := engine.store.Phases(ctx, tx, key)
				if err != nil {
					return err
				}
				start, err := ScopeWorker(s, claim.RoleImplementer, rows)
				if err != nil {
					return err
				}
				issue, err := engine.store.Issue(ctx, tx, key)
				if err != nil {
					return err
				}
				holder, held, err := record.PhaseHolder(ctx, tx, record.NewNewsClaims(*issue, nil), engine.store, *issue, "implementer-2")
				if err != nil {
					return err
				}
				if fence != want || start != want || !held || holder.Token != want {
					return fmt.Errorf("the fence names %s, the start %s and the news holder %s (held %t), want each %s", fence, start, holder.Token, held, want)
				}
				return nil
			})
		})
	}
}
