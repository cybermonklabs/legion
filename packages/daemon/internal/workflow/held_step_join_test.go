package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// waitingSteps is a plan whose tasks y and d wait at their steps: task m runs its step of the
// implementer keyed k; task y's step, of agent k too, waits for k, and task d's step, which needs c,
// waits for its join. y's own tester, keyed y, attests y's work after it, so a version that changes
// y's text is no change of a task no step attests (plan.UnattestedSince). Task z, needing m, y and d
// and never started, is the plan's one task that no task needs, as intake requires
// (record.HoldPlanSinks), and each later version keeps such a z, with its own tester for the same
// reason. It answers the pool, the engine, the issue and the function that applies a fact.
func waitingSteps(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue, func(string, intake.Fact) intake.Result) {
	t.Helper()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "c", steps: []string{"reviewer"}, state: record.TaskDone, place: stepPlace(1)},
		keyedTask{id: "m", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "y", steps: []string{"implementer:k", "tester:y"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "d", steps: []string{"tester"}, needs: []string{"c"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "z", steps: []string{"implementer", "tester:zt"}, needs: []string{"m", "y", "d"}, state: record.TaskWaiting})
	seedTaskBranch(t, pool, root.Key, "m", "legion/"+root.Key)
	seedTaskBranch(t, pool, root.Key, "y", "legion/"+root.Key+".y")
	seedTaskBranch(t, pool, root.Key, "d", "legion/"+root.Key+".d")
	seedRecord(t, pool, func(tx pgx.Tx) error {
		since := stepClock.Add(time.Second)
		return record.NewStore().SetStepWait(t.Context(), tx, root.Key, root.Generation, "y", record.StepWaitAgent, &since)
	})
	joinWaits(t, pool, root.Key, root.Generation, "d")
	return pool, engine, root, applyFactsRaw(t, pool, engine)
}

// A join that completes during a hold starts nothing. It starts once after the hold releases.
func TestAJoinCompletionWaitsForTheTasksHoldToRelease(t *testing.T) {
	t.Parallel()
	lateEnd := func(root record.Issue) intake.TaskJoined {
		return intake.TaskJoined{Issue: root.Key, Generation: root.Generation, Task: "d", Branch: "legion/" + root.Key + ".d", Needs: []string{"c"}, Attempt: 1}
	}
	t.Run("the end of a join of a task held while its step waits", func(t *testing.T) {
		t.Parallel()
		pool, engine, root, apply := waitingSteps(t)
		seedRecord(t, pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			return records.HoldTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "d"), record.HoldEscalated)
		})
		heldAndWaiting := func(when string) {
			t.Helper()
			d := tasksOf(t, pool, engine, root.Key)["d"]
			if d.State != record.TaskHeld || d.Place != stepPlace(1) || d.StepWait != record.StepWaitJoin {
				t.Fatalf("task d %s stands %s at %+v and waits for %q, want held at step 1 with its step waiting for its join", when, d.State, d.Place, d.StepWait)
			}
		}
		heldAndWaiting("before the end of its join (the case's premise)")

		joinFactSpent(t, "the end of d's join while d is held", apply("task-joined:held", lateEnd(root)))

		if starts := roleStartsOf(t, pool, root.Key, claim.RoleTester); len(starts) != 0 {
			t.Fatalf("the tester's starts of %s after the end of d's join of a held task = %+v, want none", root.Key, starts)
		}
		heldAndWaiting("after the end of its join")

		// The release keeps the wait, so the same end of the join starts the step: the hold, not a
		// broken join, is what started nothing above.
		seedRecord(t, pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			return records.ReleaseTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "d"))
		})
		joinFactSpent(t, "the end of d's join after its release", apply("task-joined:released", lateEnd(root)))
		starts := roleStartsOf(t, pool, root.Key, claim.RoleTester)
		if len(starts) != 1 {
			t.Fatalf("the tester's starts of %s after the end of d's join of the released task = %+v, want d's one", root.Key, starts)
		}
		assertStartOf(t, starts[0], "d")
	})
}

// heldChildAwaitingAttestation is the wait rig's tree, in a project that runs no production check,
// with its child LEGION-209 held where its tasks put it, and the child's run takes task
// attestations: task b's own step passed, so b stands passed on the child's own branch, waiting
// for the run's final attestation, its run naming #45, its own pull request there, open, where
// bOpened says so. Task a, which merges and needs b, started after it on legion/LEGION-209.a, its
// join ended on b's passed head, and its implementer's step ran with #43 as its own pull request;
// its implementer's failed claim then held it there, with no reason (record.Store.HoldTask), so the
// child stands held from implementing. The root stands in implementing, and the root's architect
// holds its claim as session-architect. Its rows are written through the store in the daemon's
// order.
func heldChildAwaitingAttestation(t *testing.T, bOpened bool) *waitRig {
	t.Helper()
	pool := attestationPool(t)
	// The child's run started at its first phase, before either step ran, as a run of this release
	// starts (record.Store.MarkRunStarted), so it takes task attestations.
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().MarkRunStarted(t.Context(), tx, waitChild, waitGeneration, waitRoot, waitMergedAt.Add(-time.Hour), true)
	})
	needed := planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskPassed, place: stepPlace(1)}
	merges := planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"b"}, state: record.TaskRunning,
		place: stepPlace(1)}
	rig := newWaitRigOn(t, pool, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	// a's arrival at its implementer's step showed the child in implementing's status.
	parent, status := waitRoot, PhaseStatus(phase.Implementing)
	seedIssue(t, pool, record.Issue{Key: waitChild, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: waitChild, Parent: &parent, Phase: phase.Implementing, Generation: waitGeneration, Status: status, DispatchStatus: status, Rank: "V",
		LastDispatchSeq: 1})
	seedTasks(t, pool, waitChild, waitGeneration, needed, merges)
	// b started first, on the child's own branch, and a after it, on a branch of its own.
	seedTaskBranch(t, pool, waitChild, "b", claim.IssueBranch(waitChild))
	seedTaskBranch(t, pool, waitChild, "a", claim.IssueBranch(waitChild)+".a")
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitChild, Repo: waitRepo, Number: waitChildNumber,
		Branch: claim.IssueBranch(waitChild) + ".a", Base: "main", HeadSHA: headTwo, Failing: []string{}})
	seedArchitectClaim(t, pool, waitRoot)
	assertAttestationRun(t, pool, waitChild, waitGeneration)
	ran := waitMergedAt.Add(-time.Hour)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		// a's start waited for the join of b, which ended on b's passed head (the workflow's taskJoined).
		if _, err := records.WaitForJoin(ctx, tx, waitChild, waitGeneration, "a", ran); err != nil {
			return err
		}
		if err := records.SetJoinedHeads(ctx, tx, waitChild, waitGeneration, "a", "joined-a", map[string]string{"b": "head-b"}); err != nil {
			return err
		}
		if err := records.SetJoinResult(ctx, tx, waitChild, waitGeneration, "a", nil, false); err != nil {
			return err
		}
		return records.SetStepWait(ctx, tx, waitChild, waitGeneration, "a", record.StepWaitNone, nil)
	})
	if bOpened {
		// A run names the own pull request its branch holds at its start (record.Store.StartRun):
		// #45, b's own, on the child's own branch, at head-b.
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitChild, Repo: waitRepo, Number: 45,
			Branch: claim.IssueBranch(waitChild), Base: "main", HeadSHA: "head-b", Failing: []string{}})
	}
	// The ended run of a's step names #43 (record.Store.MergeRunPullRequestRow), and b's ended run is
	// the entry its attestation read takes.
	for _, task := range []planTask{needed, merges} {
		seedRunAt(t, pool, waitChild, waitGeneration, record.StepPlace{Task: task.id, Kind: record.PlaceStep, Place: 1},
			agentClaim(t, waitChild, task.agents[0]), record.RunEntry{Entry: 1}, ran, false)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		return records.HoldTask(t.Context(), tx, storedTaskID(t, tx, records, waitChild, waitGeneration, "a"), "")
	})
	standAsRows(t, pool, waitChild)
	if child := rig.issue(waitChild); child.Phase != phase.Held || child.Hold == nil || child.Hold.From != phase.Implementing || child.Hold.Reason != "" {
		t.Fatalf("%s after a's hold stands in %s with hold %+v, want held from implementing with no reason: the fixture's premise", waitChild, child.Phase, child.Hold)
	}
	return rig
}
