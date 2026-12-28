package workflow

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func twoReviewerClaims(t *testing.T) (*pgxpool.Pool, *Engine, claim.Token) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	steps := []string{"implementer", "reviewer"}
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: steps, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "b", steps: steps, agents: []claim.Agent{"implementer-2", "reviewer-2"}, state: record.TaskRunning, place: stepPlace(2)},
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
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2},
		agentClaim(t, root.Key, "reviewer-old"), record.RunEntry{Entry: 2}, stepClock, false)
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2}, second, record.RunEntry{Entry: 3}, stepClock, true)
	return pool, engine, second
}

func TestAFailureOrARetryNamingAClaimIsOfThatClaimsTask(t *testing.T) {
	t.Parallel()
	t.Run("the failure of the second claim", func(t *testing.T) {
		t.Parallel()
		pool, engine, second := twoReviewerClaims(t)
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
	for _, tc := range []struct {
		name, task string
		agent      claim.Agent
		entry      int64
	}{
		{"a retry of the second claim", "b", "reviewer-2", 3},
		{"a retry of the first claim", "a", "reviewer", 5},
		{"a retry of b's superseded claim", "", "reviewer-old", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const key = "LEGION-208"
			pool, engine, _ := twoReviewerClaims(t)
			beforeA, beforeB := keptOf(t, pool, engine, "a"), keptOf(t, pool, engine, "b")
			named := agentClaim(t, key, tc.agent)
			result := applyFacts(t, pool, engine)("retry", intake.RestartPhase{Issue: key, Role: claim.RoleReviewer, Claim: named})
			starts := roleStartsOf(t, pool, key, claim.RoleReviewer)
			if tc.entry == 0 {
				if result.Refusal == nil || result.Refusal.Code != "PHASE_NOT_RESTARTED" || len(starts) != 0 {
					t.Fatalf("the stale retry of %s = %+v with starts %+v, want PHASE_NOT_RESTARTED and no start", named, result.Refusal, starts)
				}
			} else {
				if result.Refusal != nil || len(starts) != 1 || startClaim(t, key, starts[0]) != named || starts[0].Entry != tc.entry || !starts[0].ResendEntry {
					t.Fatalf("the retry of %s = %+v with starts %+v, want entry %d re-sent to that claim", named, result.Refusal, starts, tc.entry)
				}
				assertStartOf(t, starts[0], tc.task)
			}
			if a, b := keptOf(t, pool, engine, "a"), keptOf(t, pool, engine, "b"); !reflect.DeepEqual(a, beforeA) || !reflect.DeepEqual(b, beforeB) {
				t.Fatalf("the retry changed the tasks: a = %+v, want %+v; b = %+v, want %+v", a, beforeA, b, beforeB)
			}
		})
	}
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
				start, err := placeClaim(s, s.standsAt())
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
