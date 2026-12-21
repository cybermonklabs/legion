package admit

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// heldBeneath is the open issue beneath the parent holdForChildren holds for its children.
const heldBeneath = "LEGION-10"

// ownersArchitect is the architect of key's own claim, the owner a plan these tests give names.
func ownersArchitect(t *testing.T, key string) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	architect, err := claim.NewToken(project, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	return architect
}

// planByOwner writes key's plan `implementer tester` at its generation, in place of the plan of
// one task its seed walked, which it deletes, with task a running at place, as the plan's walk
// leaves it there: the seed again of key at the phase of place moves task a there, with its runs,
// and ends the open run of the deleted plan's task (seedIssueAt).
func planByOwner(t *testing.T, pool *pgxpool.Pool, key string, place record.TaskPlace) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		stored, err := records.Issue(ctx, tx, key)
		if err != nil || stored == nil {
			t.Fatalf("read %s: %v", key, err)
		}
		v := record.PlanVersion{Issue: key, Generation: stored.Generation, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: ownersArchitect(t, key), GivenAt: fixedNow}
		task := record.PlanTask{Issue: key, Generation: stored.Generation, Task: "a", PlanVersion: 2, BlockText: "Build the widget.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: key, Generation: stored.Generation, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: key, Generation: stored.Generation, Task: "a", Position: 2, Role: "tester", Type: "testing"},
		}
		at := record.PhaseAt(record.Line(steps, true), place, record.TaskRunning)
		for _, put := range []func() error{
			func() error { return records.DeletePlan(ctx, tx, key, stored.Generation) },
			func() error { return records.PutPlan(ctx, tx, v, []record.PlanTask{task}, steps) },
			func() error { return seedIssueAt(ctx, tx, records, *stored, at) },
		} {
			if err := put(); err != nil {
				t.Fatalf("seed the plan of %s: %v", key, err)
			}
		}
	})
}

// stopByOwner is the owner's stop_task of task a of key, the fact the route applies: the task's
// running step ends stopped, and key is held for its stopped task.
func stopByOwner(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine intake.Handler, key string) {
	t.Helper()
	stop := intake.TaskStopped{Issue: key, Task: "a", By: ownersArchitect(t, finishedRoot), Generation: issue(t, pool, key).Generation}
	result, err := applyRankedFact(t, context.Background(), pool, "api", "stop-"+key, stop, engine, admission)
	if err != nil || result.Refusal != nil {
		t.Fatalf("the owner's stop of task a of %s = %+v, %v; want it taken", key, result.Refusal, err)
	}
}

// holdForChildren holds key, whose plan holds task a at its retro, for the open issue heldBeneath
// in implementing beneath it, as the transition does only while a hold on its acceptance holds it
// (workflow's retroHeld), and the last one's leave starts the retro.
func holdForChildren(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		held, err := records.Issue(ctx, tx, key)
		if err != nil || held == nil {
			t.Fatalf("read %s: %v", key, err)
		}
		held.Phase, held.Hold = phase.Held, &record.Hold{From: phase.Retro, Reason: record.HoldForChildren}
		parent := key
		for _, put := range []error{
			seedPut(ctx, tx, records, *held),
			seedPut(ctx, tx, records, record.Issue{Key: heldBeneath, Repo: held.Repo, DefaultBranch: "main", GitHubRepo: held.GitHubRepo, Tree: held.Tree,
				Project: testProject, Title: heldBeneath, Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
				Rank: "C", LastDispatchSeq: 3}),
		} {
			if put != nil {
				t.Fatalf("seed the hold of %s for %s: %v", key, heldBeneath, put)
			}
		}
	})
}

// workStarts is how many supervise starts of issue carry a task: the work of a phase, which a
// task-less start of a role that has run (startMidPhaseMembers) does not give.
func workStarts(t *testing.T, pool *pgxpool.Pool, issue string) int {
	t.Helper()
	n := 0
	for _, effect := range effects(t, pool) {
		if request, ok := effect.payload.(record.SuperviseRequest); ok && effect.issue == issue && request.Op == "start" && request.Task != "" {
			n++
		}
	}
	return n
}

// The fifth path that resumes work, a re-admission's promotion (startMidPhaseMembers), read
// against two holds (workflow's TestAStoppedTaskAndAHeldParentGetNoWork reads the other four):
// the owner's stop and a retro held by a root that rests on the parent's approval.
// A member held in either has no owner, since held has no role
// (record.Issue.RunWorkerAt), so no phase worker of it is started and no start carries it work; a role of it
// that has run comes back with no task, as each held member's does today. Nor does its step start
// again: the stopped task's step, task a's step 2, ended stopped when its owner stopped it, and it
// stays so until a later version of the plan starts the task again, and a parent held for a
// resting root has started no retro (workflow's StartStepRecord). The control has neither hold.
// Its member held from testing by a failed claim and its member in retro each start their step
// again, and the one in retro gets its implementer's phase work.
func TestAStoppedTaskAndAHeldParentGetNoWorkFromAPromotion(t *testing.T) {
	t.Parallel()
	t.Run("a stopped task and a parent held for a resting root", func(t *testing.T) {
		pool, admission, engine := seedFinishingTree(t)
		planByOwner(t, pool, heldTesting, record.TaskPlace{Kind: record.PlaceStep, Position: 2})
		stopByOwner(t, pool, admission, engine, heldTesting)
		planByOwner(t, pool, inRetro, record.TaskPlace{Kind: record.PlaceStep, Position: 2})
		parent := issue(t, pool, inRetro)
		parent.Phase, parent.Hold = phase.Held, &record.Hold{From: phase.Retro, Reason: record.HoldForChildren}
		putIssue(t, pool, parent)
		const resting = "LEGION-11"
		root := quietRootRecord(resting, "V", phase.Retro)
		root.ViewOf = inRetro
		putIssue(t, pool, root)
		seedLifecycle(t, pool, resting)
		seedGate(t, pool, record.DesignGate{Issue: resting, ArtifactID: "resting-spec", LatestVersion: 1,
			EverOpened: true, RestsOn: []string{inRetro}})
		holds := map[string]record.Hold{}
		for _, key := range []string{heldTesting, inRetro} {
			holds[key] = *issue(t, pool, key).Hold
		}
		closeFinishingTree(t, pool, admission, engine)
		assertHeldForChildren(t, pool, inRetro, "before reopening the tree")
		assertStepWrites(t, pool, inRetro)
		inTx(t, pool, func(tx pgx.Tx) {
			roots, err := record.RestingRoots(t.Context(), tx, record.NewStore(), inRetro)
			if err != nil || len(roots) != 1 || roots[0].Key != resting {
				t.Fatalf("roots resting on %s before promotion = %+v, %v; want %s", inRetro, roots, err, resting)
			}
		})
		reopenFinishingTree(t, pool, admission, engine)

		if root := issue(t, pool, finishedRoot); root.Generation != 2 || root.Lingers() {
			t.Fatalf("the reopened root = %#v, want generation 2, no longer lingering: the promotion this case reads did not run", root)
		}
		assertStepWrites(t, pool, heldTesting, end("stopped", "step", 2, 1, 1).of("a"))
		assertStepWrites(t, pool, inRetro)
		for _, held := range []struct {
			key    string
			from   phase.Phase
			reason record.HoldReason
		}{{heldTesting, phase.Testing, record.HoldTaskStopped}, {inRetro, phase.Retro, record.HoldForChildren}} {
			if n := workStarts(t, pool, held.key); n != 0 {
				t.Errorf("the promotion wrote %d starts carrying work for %s, want none", n, held.key)
			}
			want := holds[held.key]
			if got := issue(t, pool, held.key); got.Phase != phase.Held || got.Hold == nil ||
				got.Hold.From != held.from || got.Hold.Reason != held.reason || !sameHoldSince(got.Hold.Since, want.Since) {
				t.Errorf("%s after the promotion = %s with hold %+v, want held from %s for %s still, begun at %v", held.key, got.Phase, got.Hold, held.from, held.reason, want.Since)
			}
		}
	})

	t.Run("the default tasks resume in the absence of those holds", func(t *testing.T) {
		pool, admission, engine := seedFinishingTree(t)
		closeFinishingTree(t, pool, admission, engine)
		reopenFinishingTree(t, pool, admission, engine)

		assertStepWrites(t, pool, heldTesting, end("stopped", "step", 3, 1, 1), start("step", 3, 1, 2))
		assertStepWrites(t, pool, inRetro, end("stopped", "retro", 0, 1, 1), start("retro", 0, 1, 2))
		if n := phaseStarts(t, pool, inRetro, claim.RoleImplementer, phase.Retro); n != 1 {
			t.Fatalf("the promotion started %s's implementer in retro %d times, want once", inRetro, n)
		}
	})
}

// A promotion of a root held at no act with an unknown hold origin tells its architect what the
// record knows: held, with no phase worker, actor or reason invented. The root and its task keep
// that hold, so the held slot policy still applies, not the admitted policy of a task at no act.
// The task datum is the step-run migration's output; workflow's
// TestALegacyHoldOfNoKnownOriginKeepsTheHeldRuleThroughTheStepRunUpgrade proves that upgrade and
// reconciliation produce it. Here the admission's own startMidPhaseMembers builds and queues the
// notice and walks the root through its member-start path, without starting a worker or step.
func TestAPromotionPreservesAHeldRootsUnknownOriginWithoutStartingAStep(t *testing.T) {
	t.Parallel()
	heldKeeps, admittedKeeps := keepingNoSlotIn(phase.Admitted), keepingNoSlotIn(phase.Held)
	for _, policy := range []struct {
		rule  record.SlotRule
		keeps bool
	}{{heldKeeps, true}, {admittedKeeps, false}} {
		t.Run(policy.rule.Name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := ruledAdmission(t, 1, policy.rule, silent())
			const key = "ACME-341"
			seedSlottedInPhase(t, pool, acmeProject, key, "A", phase.Admitted, func(root *record.Issue) {
				root.DispatchStatus, root.LastDispatchSeq = "in_progress", 1
			})
			seedDefaultPlan(t, pool, key, 1)
			seeded := issue(t, pool, key)
			inTx(t, pool, func(tx pgx.Tx) {
				ctx := t.Context()
				// Only the authoritative task datum is seeded. WriteIssue computes the issue's
				// hold from it, just as the first reconciling writer after the upgrade does.
				tag, err := tx.Exec(ctx, `update plan_tasks set state = 'held', hold_origin_unknown = true
					where issue = $1 and generation = 1 and task = 'default'`, key)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("seed the migrated hold of %s: %v, %d tasks changed; want one", key, err, tag.RowsAffected())
				}
				if err := admission.engine.WriteIssue(ctx, tx, seeded); err != nil {
					t.Fatalf("reconcile the migrated hold of %s: %v", key, err)
				}
			})
			assertHeld := func(when string) {
				t.Helper()
				got := issue(t, pool, key)
				if got.Phase != phase.Held || !reflect.DeepEqual(got.Hold, &record.Hold{}) || record.StandsAt(got) != phase.Held {
					t.Fatalf("%s %s stands in %s with hold %+v, effectively %s; want held from no known phase",
						key, when, got.Phase, got.Hold, record.StandsAt(got))
				}
				if !heldKeeps.KeepsSlot(got) || admittedKeeps.KeepsSlot(got) || admission.engine.SlotRule().KeepsSlot(got) != policy.keeps {
					t.Fatalf("%s %s follows the wrong slot policy: held-only %t, admitted-only %t, admission %q %t; want true, false, %t",
						key, when, heldKeeps.KeepsSlot(got), admittedKeeps.KeepsSlot(got), policy.rule.Name,
						admission.engine.SlotRule().KeepsSlot(got), policy.keeps)
				}
				if task := taskOf(t, pool, key); task.State != record.TaskHeld || task.Place != (record.TaskPlace{}) ||
					!task.HoldOriginUnknown || task.HoldReason != "" {
					t.Fatalf("the task of %s %s = %+v, want held at no act with its origin unknown and no reason", key, when, task)
				}
			}
			assertHeld("before promotion")
			root := issue(t, pool, key)
			promoteMembers(t, pool, admission, root)
			assertHeld("after promotion")
			notices := gateNotices(t, pool, key, "held")
			if want := []record.Notice{{Kind: "held", Phase: phase.Held}}; !reflect.DeepEqual(notices, want) {
				t.Fatalf("the promotion's held notices of %s = %+v, want %+v: no role, actor or origin invented", key, notices, want)
			}
			if starts := memberStartRequests(t, pool, key); len(starts) != 0 {
				t.Fatalf("the promotion started %+v for %s, want no worker: its held task has no known origin or act", starts, key)
			}
			assertStepWrites(t, pool, key)
			inTx(t, pool, func(tx pgx.Tx) {
				runs, err := record.NewStore().Runs(t.Context(), tx, []string{key})
				if err != nil || len(runs) != 0 {
					t.Fatalf("the runs of %s after promotion = %+v, %v; want none", key, runs, err)
				}
			})
		})
	}
}

// sameHoldSince is whether two holds began at one instant (record.Hold.Since), or neither names
// when it began: each read of an issue makes its own pointer, so the pointers are never equal.
func sameHoldSince(got, want *time.Time) bool {
	if got == nil || want == nil {
		return got == want
	}
	return got.Equal(*want)
}
