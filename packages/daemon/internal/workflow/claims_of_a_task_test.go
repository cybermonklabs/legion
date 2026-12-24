package workflow

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, StepTask: "a", StepPlace: 2})
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, Claim: second, StepTask: "b", StepPlace: 2})
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2}, first, record.RunEntry{Entry: 5}, stepClock, true)
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2}, second, record.RunEntry{Entry: 3}, stepClock, true)
	return pool, engine, first, second
}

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
		assertTask(t, tasks, "b", record.TaskRunning, stepPlace(2))
		assertTask(t, tasks, "a", record.TaskRunning, stepPlace(2))
		starts := roleStartsOf(t, pool, "LEGION-208", claim.RoleReviewer)
		if len(starts) != 1 || starts[0].Claim != second || starts[0].Entry != 3 || !starts[0].ResendEntry {
			t.Fatalf("the reviewer's starts after the failure of %s = %+v, want b's entry 3 re-sent to it", second, starts)
		}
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

func TestTheWorkerOfAStepIsOneClaimBeforeItsRowStands(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	steps := []string{"implementer", "reviewer", "implementer"}
	agents := []claim.Agent{"implementer", "reviewer", "implementer-2"}
	type endedRun struct {
		place int
		agent claim.Agent
		entry int64
	}
	before := []endedRun{{1, "implementer", 1}, {2, "reviewer", 2}}
	for _, tc := range []struct {
		name       string
		at         phase.Phase
		place      record.TaskPlace
		ran        []endedRun
		generation uint64
	}{
		{name: "a numbered agent's step before its entry", at: phase.Implementing, place: stepPlace(3), ran: before, generation: 1},
		{name: "the retro after a numbered agent's step", at: phase.Retro, place: record.TaskPlace{Kind: record.PlaceRetro},
			ran: append(before, endedRun{3, "implementer-2", 3}), generation: 1},
		{name: "a numbered agent's step after a new generation", at: phase.Implementing, place: stepPlace(3), ran: before, generation: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, tc.at)
			first := planTask{id: "a", steps: steps, agents: agents, state: record.TaskRunning, place: tc.place}
			if tc.generation > 1 {
				first.place = stepPlace(2)
			}
			seedTasks(t, pool, root.Key, root.Generation, first)
			for _, run := range tc.ran {
				seedRunAt(t, pool, key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: run.place},
					agentClaim(t, key, run.agent), record.RunEntry{Entry: run.entry}, stepClock, false)
			}
			if tc.generation > 1 {
				root.Generation = tc.generation
				seedIssue(t, pool, root)
				seedTasks(t, pool, root.Key, root.Generation, planTask{id: "a", steps: steps, agents: agents, state: record.TaskRunning, place: tc.place})
			}
			want := agentClaim(t, key, "implementer-2")
			onTask(t, pool, engine, key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				entry, err := engine.entryRunOn(ctx, tx, s.issue, s.walk, claim.RoleImplementer)
				if err != nil {
					return err
				}
				earlier := entry.Entry.Entry != 0 && entry.Ref.Generation() < s.issue.Generation
				if entry.Entry.Entry != 0 && !earlier || earlier != (tc.generation > 1) {
					return fmt.Errorf("the implementer's entry where a stands = %+v, want none of generation %d: the case's premise", entry, s.issue.Generation)
				}
				fence, err := entryWorker(s, claim.RoleImplementer, entry)
				if err != nil {
					return err
				}
				start, err := placeClaim(s, s.placedAt())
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
