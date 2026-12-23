package workflow

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// twoReviewerClaims seeds LEGION-208 in reviewing with tasks a and b each at its reviewer step,
// each on its own branch with its own pull request, and c, which needs both, waiting: a's step
// runs on the reviewer's own claim and b's on its second agent's, reviewer-2 (record.PlaceAgents),
// and b stands in state b. Each step's open run is on its claim (seedRunAt), a's at the higher
// entry, so the reviewer's entry now across the issue (record.RoleEntryRun) is a's run's, the
// role's own token, while b's own run is reviewer-2's. It answers the pool, the engine, the
// reviewer's own claim and reviewer-2's.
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

// A failure or a retry that names a claim is of the task whose step that claim runs, and is held to
// the worker of that task's step. Tasks a and b of LEGION-208 each stand at a reviewer step, a's on
// the reviewer's own claim and b's on reviewer-2's, and a's run stands at the higher entry
// (twoReviewerClaims). The failure of reviewer-2 is b's (Engine.claimFailed: claimWorksOn holds the
// claim to the worker of b's step, the claim of b's open run, taskWorker): the workflow core owes
// b's entry, 3, again to reviewer-2 (worker_lost), and neither task is held.
// The operator can retry either current claim on its own entry. A stale claim that last ran b
// cannot restart b or fall back to a's live, higher-numbered entry.
//
// The faults it catches are a failure or retry that reads the role's highest entry regardless of
// claim, or a stale retry that uses the live claim instead of refusing.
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

// The worker of a task's step is one claim before that step's own run starts, for each reader of
// it: the step-worker fence of a completion and a move back (entryWorker over entryRunOn), the
// start (placeClaim, the start's own rule, record.StepRunClaim) and the holder of the step's
// design news (record.PhaseHolder) each name the claim the step's run will open on
// (record.PlaceAgents). Task
// a of the first issue, `implementer reviewer implementer` with the last step's agent implementer-2,
// stands at that third step before its entry, its first two steps' runs ended; in a second issue
// at its retro, which the agent of its last step of the type implementation runs, before the
// retro's entry, its three steps' runs ended, the third on implementer-2; and in a third at that
// third step after a new generation, whose role raised no entry yet, so the entry it stands on is
// the earlier generation's run of the first step, on the implementer's own claim
// (record.EntryRunAt). All three name `…-implementer-2`.
//
// The faults it catches are a reader of the worker that takes the role's run now across the issue
// before the step's run starts (its control: the start's or PhaseHolder's fallback to the claim of
// the role's last run of any task, under which the third step's start or news holder names
// the implementer's own claim off the first step's run), a fence that reads the role's own token at
// the retro (its control: placeClaim reading only the plan step at a step's place, under which the
// retro's fence and news holder name the implementer's own claim), and an earlier generation's run
// taken as the step's own run (its control: entryWorker naming the claim of an entry run of
// another generation, under which the new generation's fence names the implementer's own claim).
func TestTheWorkerOfAStepIsOneClaimBeforeItsRowStands(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	steps := []string{"implementer", "reviewer", "implementer"}
	agents := []claim.Agent{"implementer", "reviewer", "implementer-2"}
	// endedRun is a run of task a's step at place, ended, on agent's claim, whose start raised entry.
	type endedRun struct {
		place int
		agent claim.Agent
		entry int64
	}
	before := []endedRun{{1, "implementer", 1}, {2, "reviewer", 2}}
	for _, tc := range []struct {
		name  string
		at    phase.Phase
		place record.TaskPlace
		// ran are the runs of generation 1; generation is the one the task stands at.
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
				// The earlier generation ended at a's second step, the runs it left kept.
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
				// The premise: no run of the step raised the entry the role stands on there; after a
				// new generation the earlier generation's run stands for it (record.EntryRunAt).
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
