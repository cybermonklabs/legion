package workflow

import (
	"context"
	"reflect"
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

// A failed review ends the exact task run, and a retry or escalation of a legacy hold acts on
// the task whose claim the hold names, not the latest reviewer entry of the issue.
func TestAReviewerFailureAndLegacyRetriesBelongToTheirTasks(t *testing.T) {
	t.Parallel()
	seed := func(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue) {
		t.Helper()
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
		return pool, engine, root
	}

	t.Run("the failure of b's reviewer returns only b", func(t *testing.T) {
		pool, engine, root := seed(t)
		beforeA := keptOf(t, pool, engine, "a")
		fact := failedClaimOf(t, root.Key, claim.RoleReviewer, "reviewer-2")
		run := entryOf(t, pool, root.Key, claim.RoleReviewer)
		entry := entryOf(t, pool, root.Key, claim.RoleImplementer).Entry.Entry
		mustTake(t, "the failure of b's reviewer", applyFacts(t, pool, engine)("reviewer-2-failed", fact))

		tasks := tasksOf(t, pool, engine, root.Key)
		assertRuns(t, tasks, "b", stepPlace(1))
		assertRuns(t, tasks, "a", stepPlace(1))
		assertTask(t, tasks, "c", record.TaskWaiting, record.TaskPlace{})
		if got := keptOf(t, pool, engine, "a"); !reflect.DeepEqual(got, beforeA) {
			t.Fatalf("b's failure changed a: before %+v, after %+v", beforeA, got)
		}
		if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.Hold != nil {
			t.Fatalf("%s stands in %s (hold %+v), want implementing with no hold", root.Key, issue.Phase, issue.Hold)
		}
		assertFailureOfRunningWorker(t, pool, root.Key, claim.RoleReviewer, phase.Reviewing, fact.Cause)
		assertLegacyWorkerRetry(t, pool, root.Key,
			workerEnd{Task: "b", Claim: fact.Claim, Role: claim.RoleReviewer, Place: 2, Generation: int64(root.Generation),
				Entry: run.Entry.Entry, Result: "failed", ReturnedTo: 1},
			workerRetry{Task: "b", Claim: agentClaim(t, root.Key, "implementer-2"), Role: claim.RoleImplementer,
				Place: 1, Entry: entry + 1, MovedBack: true})
	})

	t.Run("explicit retry and escalation of legacy holds", func(t *testing.T) {
		pool, engine, root := seed(t)
		apply := applyFacts(t, pool, engine)
		seedLegacyWorkerHold(t, pool, root.Key, "b", nil)
		assertHeld(t, tasksOf(t, pool, engine, root.Key), "b", stepPlace(2), "")

		taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
		assertRuns(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2))

		mustTake(t, "the operator's retry of b's reviewer", apply("retry-reviewer-2",
			intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Claim: agentClaim(t, root.Key, "reviewer-2"), Reason: "try b again"}))
		assertRuns(t, tasksOf(t, pool, engine, root.Key), "b", stepPlace(2))
		if retries := startsIn(t, pool, root.Key, claim.RoleReviewer, phase.Reviewing); !retriedBy(t, retries, root.Key, "reviewer-2", "45") {
			t.Fatalf("the reviewer's starts of %s in reviewing = %+v, want the retry of reviewer-2 naming b's own pull request #45", root.Key, retries)
		}

		seedLegacyWorkerHold(t, pool, root.Key, "b", nil)
		mustTake(t, "the escalation of the one held task", apply("escalate", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.EscalateDecision, Reason: "b keeps failing"}))
		assertHeld(t, tasksOf(t, pool, engine, root.Key), "b", stepPlace(2), record.HoldEscalated)
		notices := noticesOfKind(t, pool, root.Key, "held")
		if len(notices) != 1 || notices[0].Reason != string(record.HoldEscalated) || notices[0].Escalation != "b keeps failing" || notices[0].Summary != "task b, step 2" {
			t.Fatalf("the held notices of %s = %+v, want the escalation of task b, step 2", root.Key, notices)
		}
		mustTake(t, "the retry of the one held task", apply("retry-the-held", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision}))
		tasks := tasksOf(t, pool, engine, root.Key)
		assertRuns(t, tasks, "b", stepPlace(2))
		assertRuns(t, tasks, "a", stepPlace(2))

		seedLegacyWorkerHold(t, pool, root.Key, "a", nil)
		seedLegacyWorkerHold(t, pool, root.Key, "b", nil)
		tasks = tasksOf(t, pool, engine, root.Key)
		assertHeld(t, tasks, "a", stepPlace(2), "")
		assertHeld(t, tasks, "b", stepPlace(2), "")
		if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.From != phase.Reviewing || issue.Hold.Reason != "" {
			t.Fatalf("%s with a and b held stands in %s (hold %+v), want held from reviewing: no task runs", root.Key, issue.Phase, issue.Hold)
		}

		// An earlier retry's start cannot satisfy the final retries' assertions.
		const lastRetry = "try both again"
		mustTake(t, "the retry of held task a", apply("retry-a", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Task: "a", Reason: lastRetry}))
		mustTake(t, "the retry of held task b", apply("retry-b", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Task: "b", Reason: lastRetry}))
		tasks = tasksOf(t, pool, engine, root.Key)
		assertRuns(t, tasks, "a", stepPlace(2))
		assertRuns(t, tasks, "b", stepPlace(2))
		if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Reviewing || issue.Hold != nil {
			t.Fatalf("%s after both retries stands in %s (hold %+v), want reviewing with no hold", root.Key, issue.Phase, issue.Hold)
		}
		retries := slices.DeleteFunc(startsIn(t, pool, root.Key, claim.RoleReviewer, phase.Reviewing), func(start record.SuperviseRequest) bool {
			return !strings.Contains(start.Task, lastRetry)
		})
		if !retriedBy(t, retries, root.Key, "reviewer", "42") || !retriedBy(t, retries, root.Key, "reviewer-2", "45") {
			t.Fatalf("reviewing starts that carry the last retry's reason = %+v, want a's reviewer told #42 and b's reviewer-2 told #45", retries)
		}
	})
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

// The single-task cases check the failure decision and the old held-task consumers separately.
func TestAOneTaskPlansReviewerFailureAndLegacyHold(t *testing.T) {
	t.Parallel()
	seed := func(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue) {
		t.Helper()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Reviewing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)})
		return pool, engine, root
	}
	t.Run("the failed reviewer returns the task without a hold", func(t *testing.T) {
		pool, engine, root := seed(t)
		reviewer := agentClaim(t, root.Key, "reviewer")
		seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2},
			reviewer, record.RunEntry{Entry: 9}, stepClock, true)
		fact := failedClaimOf(t, root.Key, claim.RoleReviewer, "reviewer")
		mustTake(t, "the failure of a's reviewer", applyFacts(t, pool, engine)("reviewer-failed", fact))
		assertRuns(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(1))
		if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.Hold != nil {
			t.Fatalf("%s after a's reviewer failed stands in %s (hold %+v), want implementing with no hold", root.Key, issue.Phase, issue.Hold)
		}
		assertFailureOfRunningWorker(t, pool, root.Key, claim.RoleReviewer, phase.Reviewing, fact.Cause)
		assertLegacyWorkerRetry(t, pool, root.Key,
			workerEnd{Task: "a", Claim: reviewer, Role: claim.RoleReviewer, Place: 2, Generation: int64(root.Generation),
				Entry: 9, Result: "failed", ReturnedTo: 1},
			workerRetry{Task: "a", Claim: agentClaim(t, root.Key, "implementer"), Role: claim.RoleImplementer,
				Place: 1, Entry: 1, MovedBack: true})
	})
	t.Run("an escalation of a legacy hold still names the task and step", func(t *testing.T) {
		pool, engine, root := seed(t)
		bootBefore(t, pool, engine)
		apply := applyFacts(t, pool, engine)
		seedLegacyWorkerHold(t, pool, root.Key, "a", nil)

		mustTake(t, "the operator's retry of a's reviewer", apply("retry-reviewer",
			intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Claim: agentClaim(t, root.Key, "reviewer"), Reason: "try a again"}))
		assertRuns(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2))
		if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Reviewing || issue.Hold != nil {
			t.Fatalf("%s after the retry stands in %s (hold %+v), want reviewing with no hold", root.Key, issue.Phase, issue.Hold)
		}
		if retries := startsIn(t, pool, root.Key, claim.RoleReviewer, phase.Reviewing); !retriedBy(t, retries, root.Key, "reviewer", "42") {
			t.Fatalf("the reviewer's starts of %s in reviewing = %+v, want the retry of a's reviewer naming pull request #42", root.Key, retries)
		}

		seedLegacyWorkerHold(t, pool, root.Key, "a", nil)
		mustTake(t, "the escalation of a", apply("escalate-a", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.EscalateDecision, Reason: "a keeps failing"}))
		assertHeld(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2), record.HoldEscalated)
		notices := noticesOfKind(t, pool, root.Key, "held")
		if len(notices) != 1 || notices[0].Phase != phase.Reviewing || notices[0].Reason != string(record.HoldEscalated) ||
			notices[0].Escalation != "a keeps failing" || notices[0].Summary != "task a, step 2" {
			t.Fatalf("the held notices of %s = %+v, want the escalation from reviewing naming task a, step 2", root.Key, notices)
		}
		mustTake(t, "the retry of the one held task", apply("retry-the-held", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision}))
		assertRuns(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2))
		if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Reviewing || issue.Hold != nil {
			t.Fatalf("%s after the retry of the one held task stands in %s (hold %+v), want reviewing with no hold", root.Key, issue.Phase, issue.Hold)
		}
	})
}

// A later version of the plan of an issue held at the release by a failed claim counts its
// held task as one that runs: LEGION-208, of one task, `implementer tester reviewer`, held
// from testing, its task at its tester's step held as the upgrade leaves the running task of an
// issue held then (store migration 20261204000100_task_held: held, with the issue's hold reason,
// none for a failed claim; seeded through seedAt's hold, holdFrom, over the plan the test writes
// first). A version that changes the task's steps is refused, naming the task, and writes nothing.
// The owner's retry then releases the hold, and the task goes on at its step, the tester started
// again.
//
// The fault it catches is a held task read as one that does not run, whose steps a version may
// change (its control: compareVersion refusing a change of a running task alone, under which Legion
// takes the version).
func TestAVersionThatChangesTheTaskOfAnIssueHeldAtTheReleaseIsRefusedAsBefore(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Testing)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
	holdFrom(t, pool, root.Key, phase.Testing)
	apply := applyFacts(t, pool, engine)
	steps := taskOf(t, pool, engine, root.Key)

	result := apply("plan:LEGION-208:1:plan-artifact:3", laterVersion(t, root.Key, root.Generation, 3,
		givenTask(t, "Build the widget.", "implementer", "reviewer")))

	if want := runningRefusal(); !reflect.DeepEqual(result.Refusal, want) {
		t.Fatalf("a version that changes the steps of held task a = %+v, want %+v: a held task is changed only in its text", result.Refusal, want)
	}
	assertHeld(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2), "")
	if task := taskOf(t, pool, engine, root.Key); task.PlanVersion != steps.PlanVersion {
		t.Fatalf("task a after the refused version is of version %d, want %d: the refusal writes nothing", task.PlanVersion, steps.PlanVersion)
	}

	mustTake(t, "the owner's retry", apply("retry", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision}))

	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Testing || issue.Hold != nil {
		t.Fatalf("%s after the retry stands in %s (hold %+v), want testing with no hold", root.Key, issue.Phase, issue.Hold)
	}
	assertRuns(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2))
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
// given no task, since no open step is the reviewer's (readyStep).
//
// The fault it catches is a held step read as one that takes work (its control: OpenStepsOf keeping
// held steps, under which the ready queues the reviewer's start).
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
}

// The issue's hold is dated when its last running task stops running. A seeded legacy hold
// beside a running task dates nothing. The owner's stop of a waiting task on an already
// held issue must not replace the original time.
func TestTheIssueHoldIsDatedByTheWriteThatHoldsTheIssue(t *testing.T) {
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

	t.Run("a's move to done leaves the issue held for c's legacy hold", func(t *testing.T) {
		pool, engine, root := cRuns(t)
		seedLegacyWorkerHold(t, pool, root.Key, "c", nil)
		tasks := tasksOf(t, pool, engine, root.Key)
		assertRuns(t, tasks, "a", stepPlace(1))
		assertHeld(t, tasks, "c", stepPlace(1), "")
		if issue := storedIssue(t, pool, root.Key); issue.Phase == phase.Held || issue.Hold != nil || dated(t, pool, root.Key) != 0 {
			t.Fatalf("%s after c's legacy hold stands in %s with hold %+v and %d hold times, want it running where a runs, with no hold and no time",
				root.Key, issue.Phase, issue.Hold, dated(t, pool, root.Key))
		}

		clockReads(engine, later)
		taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")

		tasks = tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "a", record.TaskDone, stepPlace(1))
		assertHeld(t, tasks, "c", stepPlace(1), "")
		issue := held(t, pool, root.Key, "after a's implementation passed", later)
		if issue.Hold.From != phase.Reviewing || issue.Hold.Reason != "" {
			t.Fatalf("%s after a's implementation passed has hold %+v, want held from reviewing for c's legacy hold", root.Key, issue.Hold)
		}
	})

	t.Run("the owner's stop of the last running task dates the hold", func(t *testing.T) {
		pool, engine, root := cRuns(t)
		mustTake(t, "the owner's stop of a", applyFacts(t, pool, engine)("stop-a", ownersStop(t, root, "a")))
		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskStopped, stepPlace(1))
		if issue := storedIssue(t, pool, root.Key); issue.Phase == phase.Held || issue.Hold != nil || dated(t, pool, root.Key) != 0 {
			t.Fatalf("%s after a's stop stands in %s with hold %+v and %d hold times, want it running where c runs, with no hold and no time",
				root.Key, issue.Phase, issue.Hold, dated(t, pool, root.Key))
		}

		clockReads(engine, later)
		mustTake(t, "the owner's stop of c", applyFacts(t, pool, engine)("stop-c", ownersStop(t, root, "c")))

		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "a", record.TaskStopped, stepPlace(1))
		assertTask(t, tasks, "c", record.TaskStopped, stepPlace(1))
		held(t, pool, root.Key, "after the owner's stop of the last running task", later)
	})

	t.Run("d's stop keeps the moment the issue first stood held", func(t *testing.T) {
		pool, engine, root := cRuns(t)
		apply := applyFacts(t, pool, engine)
		seedLegacyWorkerHold(t, pool, root.Key, "c", nil)
		clockReads(engine, later)
		mustTake(t, "the owner's stop of a", apply("stop-a", ownersStop(t, root, "a")))
		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "a", record.TaskStopped, stepPlace(1))
		assertHeld(t, tasks, "c", stepPlace(1), "")
		assertTask(t, tasks, "d", record.TaskWaiting, record.TaskPlace{})
		held(t, pool, root.Key, "after the owner's stop of a, with c held", later)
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
		assertTask(t, tasks, "a", record.TaskStopped, stepPlace(1))
		assertHeld(t, tasks, "c", stepPlace(1), "")
		assertTask(t, tasks, "d", record.TaskStopped, record.TaskPlace{})
		held(t, pool, root.Key, "after the owner's stop of d", later)
	})
}
