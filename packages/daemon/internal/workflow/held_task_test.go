package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// failedClaimOf is the failure of the claim of agent on key, whose role is role, as the daemon
// applies it: with the claim, named as the daemon names it (intake.NamedClaim: none for the role's
// own token), its cause, its counters and their limits.
func failedClaimOf(t *testing.T, key string, role claim.Role, agent claim.Agent) intake.ClaimFailed {
	t.Helper()
	failed := failedClaim(key, role)
	named, err := record.SuperviseClaimNamed("legion", key, role, agentClaim(t, key, agent))
	if err != nil {
		t.Fatalf("the claim of %s on %s as the daemon names it: %v", agent, key, err)
	}
	failed.Claim = named
	return failed
}

// assertHeld fails unless task of tasks is held at place for reason.
func assertHeld(t *testing.T, tasks map[string]record.PlanTask, task string, place record.TaskPlace, reason record.HoldReason) {
	t.Helper()
	assertTask(t, tasks, task, record.TaskHeld, place)
	if got := tasks[task].HoldReason; got != reason {
		t.Fatalf("task %s is held for %q, want %q", task, got, reason)
	}
}

// assertRuns fails unless task of tasks runs at place with no hold reason.
func assertRuns(t *testing.T, tasks map[string]record.PlanTask, task string, place record.TaskPlace) {
	t.Helper()
	assertTask(t, tasks, task, record.TaskRunning, place)
	if got := tasks[task].HoldReason; got != "" {
		t.Fatalf("task %s runs holding the reason %q, want none", task, got)
	}
}

// A failed claim holds the task of its agent's step and no other: task a implements and task b is
// at its review, each step its own agent's, and c, which needs both, waits; b took a branch
// of its own, whose pull request is #45, and a the issue's own, whose pull request is
// #42. The claim of b's reviewer, reviewer-2, fails: b is held at its review for the failed claim,
// a runs on, the issue stands in implementing with no hold, and the owner's held notice names the
// task and the step, `task b, step 2`. a's implementation then moves a to its review, whose entry
// makes the reviewer's phases row run a's step. The operator's retry of reviewer-2's claim releases
// b at its review and starts reviewer-2 again, told b's own pull request #45. A second failure of
// reviewer-2 holds b again, the owner's escalation, which names no claim, holds b for that reason,
// and a retry that names no claim while b alone is held releases it. With a's reviewer and b's both
// failed, a and b are both held and the issue stands held from the review; a retry naming each held
// task in turn releases it and starts its agent, told its own pull request.
//
// The fault it catches is a failed claim judged by the claim the reviewer's phases row names, which
// runs whichever task's review entered last and names the reviewer's own claim while no completion
// wrote one (its control: claimFailed's fence on the role's row, stepWorker with no plan, under
// which a failure of reviewer-2 holds nothing).
func TestAFailedClaimHoldsItsTaskAndTheOtherGoesOn(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-2", "reviewer-2"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		for _, task := range []string{"b", "a"} {
			if _, err := record.NewStore().AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, record.NewStore(), root.Key, root.Generation, task)); err != nil {
				return err
			}
		}
		return nil
	})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 45,
		Branch: "legion/LEGION-208.b", HeadSHA: "head-b", Failing: []string{}})
	taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
	apply := applyFacts(t, pool, engine)

	mustTake(t, "the failure of b's reviewer", apply("reviewer-2-failed", failedClaimOf(t, root.Key, claim.RoleReviewer, "reviewer-2")))

	tasks := tasksOf(t, pool, engine, root.Key)
	assertHeld(t, tasks, "b", stepPlace(2), "")
	assertRuns(t, tasks, "a", stepPlace(1))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.Hold != nil {
		t.Fatalf("%s after b's reviewer failed stands in %s (hold %+v), want implementing with no hold: a runs on", root.Key, issue.Phase, issue.Hold)
	}
	held := noticesOfKind(t, pool, root.Key, "held")
	if len(held) != 1 || held[0].Role != claim.RoleReviewer || held[0].Phase != phase.Reviewing || held[0].Summary != "task b, step 2" || held[0].Reason != "" {
		t.Fatalf("the held notices of %s = %+v, want one of the reviewer's hold from reviewing naming task b, step 2, with no reason", root.Key, held)
	}

	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
	assertRuns(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2))

	mustTake(t, "the operator's retry of b's reviewer", apply("retry-reviewer-2",
		intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Claim: agentClaim(t, root.Key, "reviewer-2"), Reason: "try b again"}))
	assertRuns(t, tasksOf(t, pool, engine, root.Key), "b", stepPlace(2))
	if retries := startsIn(t, pool, root.Key, claim.RoleReviewer, phase.Reviewing); !retriedBy(t, retries, root.Key, "reviewer-2", "45") {
		t.Fatalf("the reviewer's starts of %s in reviewing = %+v, want the retry's of b's agent reviewer-2, naming b's own pull request #45", root.Key, retries)
	}

	mustTake(t, "the second failure of b's reviewer", apply("reviewer-2-failed-again", failedClaimOf(t, root.Key, claim.RoleReviewer, "reviewer-2")))
	assertHeld(t, tasksOf(t, pool, engine, root.Key), "b", stepPlace(2), "")
	mustTake(t, "the escalation of the one held task", apply("escalate", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.EscalateDecision, Reason: "b keeps failing"}))
	assertHeld(t, tasksOf(t, pool, engine, root.Key), "b", stepPlace(2), record.HoldEscalated)
	held = noticesOfKind(t, pool, root.Key, "held")
	if last := held[len(held)-1]; last.Reason != string(record.HoldEscalated) || last.Escalation != "b keeps failing" || last.Summary != "task b, step 2" {
		t.Fatalf("the newest held notice of %s = %+v, want the escalation of task b, step 2, for %q", root.Key, last, "b keeps failing")
	}
	mustTake(t, "the retry of the one held task", apply("retry-the-held", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision}))
	tasks = tasksOf(t, pool, engine, root.Key)
	assertRuns(t, tasks, "b", stepPlace(2))
	assertRuns(t, tasks, "a", stepPlace(2))

	mustTake(t, "the failure of a's reviewer", apply("reviewer-failed", failedClaimOf(t, root.Key, claim.RoleReviewer, "reviewer")))
	mustTake(t, "the third failure of b's reviewer", apply("reviewer-2-failed-third", failedClaimOf(t, root.Key, claim.RoleReviewer, "reviewer-2")))
	tasks = tasksOf(t, pool, engine, root.Key)
	assertHeld(t, tasks, "a", stepPlace(2), "")
	assertHeld(t, tasks, "b", stepPlace(2), "")
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.From != phase.Reviewing || issue.Hold.Reason != "" {
		t.Fatalf("%s with a and b held stands in %s (hold %+v), want held from reviewing: no task runs", root.Key, issue.Phase, issue.Hold)
	}

	// The last retry's reason is carried by its own starts alone, so the start an earlier retry
	// left, which a retry that starts no agent again would leave in place, answers none of it.
	const lastRetry = "try both again"
	mustTake(t, "the retry of held task a", apply("retry-a", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Task: "a", Reason: lastRetry}))
	mustTake(t, "the retry of held task b", apply("retry-b", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Task: "b", Reason: lastRetry}))
	tasks = tasksOf(t, pool, engine, root.Key)
	assertRuns(t, tasks, "a", stepPlace(2))
	assertRuns(t, tasks, "b", stepPlace(2))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Reviewing || issue.Hold != nil {
		t.Fatalf("%s after the retry of each held task stands in %s (hold %+v), want reviewing with no hold", root.Key, issue.Phase, issue.Hold)
	}
	retries := slices.DeleteFunc(startsIn(t, pool, root.Key, claim.RoleReviewer, phase.Reviewing), func(start record.SuperviseRequest) bool {
		return !strings.Contains(start.Task, lastRetry)
	})
	if !retriedBy(t, retries, root.Key, "reviewer", "42") || !retriedBy(t, retries, root.Key, "reviewer-2", "45") {
		t.Fatalf("the reviewer's starts of %s in reviewing that carry the last retry's reason = %+v, want the retry of a's agent reviewer told #42 and of b's agent reviewer-2 told #45", root.Key, retries)
	}
}

// An issue held at the upgrade goes on from its hold: an issue of one task, `implementer tester
// reviewer`, held from testing, whose task stands held at its tester's step as the upgrade writes
// it (store migration 20261204000100_task_held: held, with the issue's hold reason, none for a
// failed claim; seeded through seedAt's hold, holdFrom, over the plan the test writes first), is
// retried by its owner with no claim named. The retry restarts the tester, the issue stands in
// testing with no hold, and its task runs at step 2 with no hold reason.
//
// The fault it catches is a retry that releases the issue and leaves its task held, so that no
// path that resumes work reaches the step again (its control: retryPhase without the release of
// the task, which leaves the held task held).
func TestAnIssueHeldAtTheReleaseIsRetriedAsBefore(t *testing.T) {
	t.Parallel()
	t.Run("held before retry", func(t *testing.T) {
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Testing)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
		root.Hold = &record.Hold{From: phase.Testing}
		// Seed the record facts without asking the phase derivation to admit its own fixture.
		seeded := recordtest.Seed(t, pool, root, phase.Held)
		var stored *record.StoredPlan
		seedRecord(t, pool, func(tx pgx.Tx) error {
			var err error
			stored, err = record.NewStore().Plan(t.Context(), tx, root.Key, root.Generation)
			return err
		})
		if stored == nil {
			t.Fatal("the held issue has no stored plan")
		}
		assertHeld(t, tasksIn(stored), "a", stepPlace(2), "")

		at, hold := derivedStanding(seeded, walksOf(root.Key, stored))
		if at != phase.Held || hold == nil || hold.From != phase.Testing || hold.Reason != "" {
			t.Fatalf("%s before retry derives to %s (hold %+v), want held from testing for the migrated failed claim's empty reason", root.Key, at, hold)
		}
	})
	t.Run("retry restarts the held step", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Testing)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
		holdFrom(t, pool, root.Key, phase.Testing)

		mustTake(t, "the retry", applyFacts(t, pool, engine)("retry", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision}))

		if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Testing || issue.Hold != nil {
			t.Fatalf("%s after the retry stands in %s (hold %+v), want testing with no hold", root.Key, issue.Phase, issue.Hold)
		}
		assertRuns(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2))
		if starts := startsIn(t, pool, root.Key, claim.RoleTester, phase.Testing); len(starts) != 1 || !starts[0].ResendEntry {
			t.Fatalf("the tester's starts of %s in testing = %+v, want the retry's one", root.Key, starts)
		}
	})
}

// A failed claim of the one task of a plan of one holds that task, as it holds one task of
// several, and its issue with it, since no other task runs: task a, `implementer reviewer`, at its
// review. The claim of its reviewer fails: a is held at its review for the failed claim, and the
// issue stands held from reviewing. The owner's held notice names the task and its step, as for a
// plan of several tasks, since no reader branches on the plan's count of tasks (heldSummary): its
// summary reads `task a, step 2`. The operator's retry of the reviewer's claim releases a at its
// review and starts its reviewer's agent again, told the issue's pull request #42; after a second
// failure an escalation holds it for that reason, and its held notice names the task too; and a
// retry that names no claim releases the one held task.
//
// The fault it catches is a held notice of a plan of one task that names no task (its control:
// heldSummary answering "" for a plan of one task, so each summary is empty).
func TestAFailedClaimOfThePlansOneTaskHoldsItsTaskAndNamesIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)})
	apply := applyFacts(t, pool, engine)

	mustTake(t, "the failure of a's reviewer", apply("reviewer-failed", failedClaimOf(t, root.Key, claim.RoleReviewer, "reviewer")))

	assertHeld(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2), "")
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.From != phase.Reviewing || issue.Hold.Reason != "" {
		t.Fatalf("%s after a's reviewer failed stands in %s (hold %+v), want held from reviewing: no task runs", root.Key, issue.Phase, issue.Hold)
	}
	held := noticesOfKind(t, pool, root.Key, "held")
	if len(held) != 1 || held[0].Role != claim.RoleReviewer || held[0].Phase != phase.Reviewing || held[0].Summary != "task a, step 2" || held[0].Reason != "" {
		t.Fatalf("the held notices of %s = %+v, want one of the reviewer's hold from reviewing with the summary %q and no reason", root.Key, held, "task a, step 2")
	}

	mustTake(t, "the operator's retry of a's reviewer", apply("retry-reviewer",
		intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Claim: agentClaim(t, root.Key, "reviewer"), Reason: "try a again"}))
	assertRuns(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Reviewing || issue.Hold != nil {
		t.Fatalf("%s after the retry of a stands in %s (hold %+v), want reviewing with no hold", root.Key, issue.Phase, issue.Hold)
	}
	if retries := startsIn(t, pool, root.Key, claim.RoleReviewer, phase.Reviewing); !retriedBy(t, retries, root.Key, "reviewer", "42") {
		t.Fatalf("the reviewer's starts of %s in reviewing = %+v, want the retry's of a's agent reviewer, naming the pull request #42", root.Key, retries)
	}

	mustTake(t, "the second failure of a's reviewer", apply("reviewer-failed-again", failedClaimOf(t, root.Key, claim.RoleReviewer, "reviewer")))
	mustTake(t, "the escalation of a", apply("escalate-a", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.EscalateDecision, Reason: "a keeps failing"}))
	assertHeld(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2), record.HoldEscalated)
	held = noticesOfKind(t, pool, root.Key, "held")
	if last := held[len(held)-1]; len(held) != 3 || last.Phase != phase.Reviewing || last.Reason != string(record.HoldEscalated) || last.Escalation != "a keeps failing" ||
		last.Summary != "task a, step 2" || held[1].Summary != "task a, step 2" {
		t.Fatalf("the held notices of %s = %+v, want three, the last the escalation from reviewing for %q, each naming %q", root.Key, held, "a keeps failing", "task a, step 2")
	}

	mustTake(t, "the retry of the one held task", apply("retry-the-held", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision}))
	assertRuns(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Reviewing || issue.Hold != nil {
		t.Fatalf("%s after the retry of the one held task stands in %s (hold %+v), want reviewing with no hold", root.Key, issue.Phase, issue.Hold)
	}
}

// A later version of the plan of an issue held at the release by a failed claim counts its
// held task as one that started: LEGION-208, of one task, `implementer tester reviewer`, held
// from testing, its task at its tester's step held as the upgrade leaves the running task of an
// issue held then (store migration 20261204000100_task_held: held, with the issue's hold reason,
// none for a failed claim; seeded through seedAt's hold, holdFrom, over the plan the test writes
// first). A version that puts a reviewer's step before the tester's and drops the last reviewer's
// is taken, as any change of a started task's steps is: the task is of the version and stays held
// at the tester's step, now step 3, which keeps its run place, 2, so the attempt held there stays
// its own. The owner's retry then releases the hold, and the task goes on at the tester's step, the
// tester started again.
//
// The fault it catches is a held task read as one that did not start, whose steps a version
// writes anew (its control: compareVersion's check of a started task leaving out held, under which
// the task stays at step 2, now the new reviewer's, and the tester's step takes the run place 3).
func TestAVersionThatChangesTheTaskOfAnIssueHeldAtTheReleaseKeepsItHeldAtItsStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Testing)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
	holdFrom(t, pool, root.Key, phase.Testing)
	apply := applyFacts(t, pool, engine)

	mustTake(t, "a version that changes the steps of held task a", apply("plan:LEGION-208:1:plan-artifact:3", laterVersion(t, root.Key, root.Generation, 3,
		givenTask(t, "Build the widget.", "implementer", "reviewer", "tester"))))

	assertHeld(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(3), "")
	if task := taskOf(t, pool, engine, root.Key); task.PlanVersion != 3 {
		t.Fatalf("task a after the version is of version %d, want 3", task.PlanVersion)
	}
	revised := planStandingOf(t, pool, engine, root.Key, root.Generation).plan
	if got, steps := stepsOfTask(revised, "a"), revised.Steps["a"]; !slices.Equal(got, []string{"implementer/implementation", "reviewer/review", "tester/testing"}) ||
		steps[2].RunPlace() != 2 {
		t.Fatalf("the steps of a after the version = %v (%+v), want the version's, the tester's at step 3 keeping its run place 2", got, steps)
	}

	mustTake(t, "the owner's retry", apply("retry", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision}))

	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Testing || issue.Hold != nil {
		t.Fatalf("%s after the retry stands in %s (hold %+v), want testing with no hold", root.Key, issue.Phase, issue.Hold)
	}
	assertRuns(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(3))
	if starts := startsIn(t, pool, root.Key, claim.RoleTester, phase.Testing); len(starts) != 1 || !starts[0].ResendEntry {
		t.Fatalf("the tester's starts of %s in testing = %+v, want the retry's one", root.Key, starts)
	}
}

// heldReview writes the plan of key at generation of three tasks: a runs at its implementer's step,
// b stands held at its reviewer's for a failed claim, each step its own agent's, and c, which needs
// both, waits; and last the copy of where those rows put key (standAsRows).
func heldReview(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	seedTasks(t, pool, key, generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-2", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		return records.HoldTask(t.Context(), tx, storedTaskID(t, tx, records, key, generation, "b"), "")
	})
	standAsRows(t, pool, key)
}

// A held task's step is among its issue's running steps, held (record.RunningStep.Held), and no
// reader of the steps that take work reads it (OpenStepsOf): task a runs at its implementer's step
// and task b stands held at its reviewer's, each step its own agent's, and c, which needs both,
// waits (heldReview). The ready of the reviewer's claim, up between turns with nothing pending, is
// given no task, since no open step is the reviewer's (readyStep); and a CI settlement of the
// issue's pull request wakes a's released implementer and not b's released reviewer
// (settlementWakeRoles).
//
// The fault it catches is a held step read as one that takes work (its control: OpenStepsOf keeping
// held steps, under which the ready queues the reviewer's start and the settlement wakes the
// reviewer).
func TestAHeldTasksStepTakesNoWork(t *testing.T) {
	t.Parallel()
	t.Run("the ready of its worker is given no task", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		heldReview(t, pool, root.Key, root.Generation)
		seedPhaseWorker(t, pool, root.Key, claim.RoleReviewer, "")
		if issue := issueOf(t, pool, engine, root.Key); !slices.ContainsFunc(issue.Running, func(step record.RunningStep) bool {
			return step.Task == "b" && step.Role == claim.RoleReviewer && step.Held
		}) {
			t.Fatalf("premise: the running steps of %s = %+v, want b's reviewer's step among them, held", root.Key, issue.Running)
		}

		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "supervise:reviewer:2:ready",
			intake.ClaimReady{Issue: root.Key, Role: claim.RoleReviewer, Launch: 2}, engine, admissionStub{}); err != nil {
			t.Fatalf("apply the reviewer's ready: %v", err)
		}

		if starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); len(starts) != 0 {
			t.Fatalf("the ready of the reviewer queued the starts %+v, want none: b's step is held", starts)
		}
	})

	t.Run("a CI settlement wakes the running task's agent alone", func(t *testing.T) {
		rig := newWakeRigOn(t, func(pool *pgxpool.Pool) { heldReview(t, pool, "LEGION-208", wakeIssueGeneration) })
		seedReleasedClaim(t, rig.pool, claim.RoleReviewer, "session-reviewer")
		var woke []claim.Token
		if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			woke, err = rig.engine.wakeOnSettlement(ctx, tx, settlement("head1", "build"))
			return err
		}); err != nil {
			t.Fatalf("wake on the settlement: %v", err)
		}
		if want := []claim.Token{wakeToken(t, claim.RoleImplementer)}; !slices.Equal(woke, want) {
			t.Fatalf("the settlement woke %v, want %v: a's implementer, and not b's reviewer, whose step is held", woke, want)
		}
	})
}

// A task held by a failed claim holds its issue only where no other task runs, and the write that
// puts the issue in held dates that hold at the engine's clock (record.Hold.Since, holdBegan), as
// every move into held does. The plan seedRolesAToE writes, where the first step starts a and b and
// b's pass leaves b done and starts c at its reviewer's step, is read three ways. In the
// first, a failed claim of c's reviewer while a runs holds c alone: the issue stands where a runs,
// with no hold and no time. An hour later a's implementation passes, a is done with no task
// running, and the move leaves the issue held for c's failed claim, which its write dates at the
// move. In the second, the owner's stop of a leaves c running; the failed claim of c's reviewer an
// hour later puts the issue in held for a's stop and c's failed claim, which its write dates at the
// failure, not at the stop, which held no issue. In the third, a's implementer fails too, which
// holds the issue for both failed claims at that moment. d, which needs a and c, waits at no act,
// and stands at admitted, not held (TaskScope.standing), as a task that waits while another task
// has started does. The owner's stop of d an hour later leaves the issue held, so its hold keeps
// the moment it began.
//
// The fault it catches is a hold of the issue that begins at no moment, or at a write that found
// the issue held already (its controls: arrive dating only a hold it was given, which leaves the
// first hold with no time; claimFailed dating nothing, which leaves the second with no time; and
// stopTask reading where the stopped task stood for the phase the issue stood in,
// `left := s.at()` for `left := stood.Phase`, under which d's stop reads admitted and dates the
// third hold again at the stop).
func TestTheIssueHeldForAFailedClaimOfATaskIsDatedWhereItsWriteHoldsIt(t *testing.T) {
	t.Parallel()
	later := stepClock.Add(time.Hour)
	// held fails unless key stands held with its hold begun at want, why being the step the test
	// reads it after, and answers the issue.
	held := func(t *testing.T, pool *pgxpool.Pool, key, why string, want time.Time) record.Issue {
		t.Helper()
		issue := storedIssue(t, pool, key)
		if issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.Since == nil || !issue.Hold.Since.Equal(want) {
			t.Fatalf("%s %s stands in %s with hold %+v, want held with its hold begun at %s", key, why, issue.Phase, issue.Hold, want.Format(time.RFC3339))
		}
		return issue
	}
	// dated is how many hold times the store holds for key (issue_holds).
	dated := func(t *testing.T, pool *pgxpool.Pool, key string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(t.Context(), "select count(*) from issue_holds where issue = $1", key).Scan(&n); err != nil {
			t.Fatalf("count the hold times of %s: %v", key, err)
		}
		return n
	}
	// cRuns is the plan at the point c starts: a runs at its implementer's step and c at its
	// reviewer's, b done.
	cRuns := func(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue) {
		t.Helper()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedRolesAToE(t, pool, root)
		firstStep(t, pool, engine, root.Key)
		taskMoves(t, pool, engine, root.Key, "b", TriggerTesterPassed, "")
		tasks := tasksOf(t, pool, engine, root.Key)
		assertRuns(t, tasks, "a", stepPlace(1))
		assertTask(t, tasks, "b", record.TaskDone, stepPlace(1))
		assertRuns(t, tasks, "c", stepPlace(1))
		return pool, engine, root
	}

	t.Run("a's move to done leaves the issue held for c's failed claim", func(t *testing.T) {
		pool, engine, root := cRuns(t)
		mustTake(t, "the failure of c's reviewer", applyFacts(t, pool, engine)("reviewer-failed", failedClaim(root.Key, claim.RoleReviewer)))
		tasks := tasksOf(t, pool, engine, root.Key)
		assertRuns(t, tasks, "a", stepPlace(1))
		assertHeld(t, tasks, "c", stepPlace(1), "")
		if issue := storedIssue(t, pool, root.Key); issue.Phase == phase.Held || issue.Hold != nil || dated(t, pool, root.Key) != 0 {
			t.Fatalf("%s after c's failed claim stands in %s with hold %+v and %d hold times, want it running where a runs, with no hold and no time",
				root.Key, issue.Phase, issue.Hold, dated(t, pool, root.Key))
		}

		clockReads(engine, later)
		taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")

		tasks = tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "a", record.TaskDone, stepPlace(1))
		assertHeld(t, tasks, "c", stepPlace(1), "")
		issue := held(t, pool, root.Key, "after a's implementation passed", later)
		if issue.Hold.From != phase.Reviewing || issue.Hold.Reason != "" {
			t.Fatalf("%s after a's implementation passed is held %+v, want held from reviewing for c's failed claim", root.Key, issue.Hold)
		}
	})

	t.Run("c's failed claim leaves the issue held for a's stop", func(t *testing.T) {
		pool, engine, root := cRuns(t)
		mustTake(t, "the owner's stop of a", applyFacts(t, pool, engine)("stop-a", ownersStop(t, root, "a")))
		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskStopped, stepPlace(1))
		if issue := storedIssue(t, pool, root.Key); issue.Phase == phase.Held || issue.Hold != nil || dated(t, pool, root.Key) != 0 {
			t.Fatalf("%s after a's stop stands in %s with hold %+v and %d hold times, want it running where c runs, with no hold and no time",
				root.Key, issue.Phase, issue.Hold, dated(t, pool, root.Key))
		}

		clockReads(engine, later)
		mustTake(t, "the failure of c's reviewer", applyFacts(t, pool, engine)("reviewer-failed", failedClaim(root.Key, claim.RoleReviewer)))

		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "a", record.TaskStopped, stepPlace(1))
		assertHeld(t, tasks, "c", stepPlace(1), "")
		held(t, pool, root.Key, "after c's failed claim", later)
	})

	t.Run("d's stop keeps the moment the failed claims' hold of the issue began", func(t *testing.T) {
		pool, engine, root := cRuns(t)
		apply := applyFacts(t, pool, engine)
		mustTake(t, "the failure of c's reviewer", apply("reviewer-failed", failedClaim(root.Key, claim.RoleReviewer)))
		clockReads(engine, later)
		mustTake(t, "the failure of a's implementer", apply("implementer-failed", failedClaim(root.Key, claim.RoleImplementer)))
		tasks := tasksOf(t, pool, engine, root.Key)
		assertHeld(t, tasks, "a", stepPlace(1), "")
		assertHeld(t, tasks, "c", stepPlace(1), "")
		assertTask(t, tasks, "d", record.TaskWaiting, record.TaskPlace{})
		held(t, pool, root.Key, "after a's failed claim, with c's held", later)
		var dAt phase.Phase
		var dHold *record.Hold
		onTask(t, pool, engine, root.Key, "d", func(_ context.Context, _ pgx.Tx, s TaskScope) error {
			dAt, dHold = s.standing()
			return nil
		})
		if dAt != phase.Admitted || dHold != nil {
			t.Fatalf("task d of %s stands in %s with hold %+v, want admitted with no hold", root.Key, dAt, dHold)
		}

		clockReads(engine, later.Add(time.Hour))
		mustTake(t, "the owner's stop of d", apply("stop-d", ownersStop(t, root, "d")))

		tasks = tasksOf(t, pool, engine, root.Key)
		assertHeld(t, tasks, "a", stepPlace(1), "")
		assertHeld(t, tasks, "c", stepPlace(1), "")
		assertTask(t, tasks, "d", record.TaskStopped, record.TaskPlace{})
		held(t, pool, root.Key, "after the owner's stop of d", later)
	})
}
