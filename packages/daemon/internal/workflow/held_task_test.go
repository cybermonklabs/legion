package workflow

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// failedClaimOf is the failure of the claim of agent on key, whose role is role, as the daemon
// applies it: with the claim, its cause, its counters and their limits.
func failedClaimOf(t *testing.T, key string, role claim.Role, agent claim.Agent) intake.ClaimFailed {
	t.Helper()
	failed := failedClaim(key, role)
	failed.Claim = agentClaim(t, key, agent)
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

// retriedBy says whether starts holds a retry of a held step (record.SuperviseRequest.ResendEntry)
// under agent's claim on key whose task names the pull request number.
func retriedBy(t *testing.T, starts []record.SuperviseRequest, key string, agent claim.Agent, number string) bool {
	t.Helper()
	token := agentClaim(t, key, agent)
	return slices.ContainsFunc(starts, func(start record.SuperviseRequest) bool {
		return start.Claim == token && start.ResendEntry && strings.Contains(start.Task, " Pull request: #"+number+".")
	})
}

// A failed claim holds the task of its agent's step and no other: task a implements and task b is
// at its review, each step its own agent's, and c, which needs both, waits; b took the branch
// legion/LEGION-208.b, whose pull request is #45, and a the issue's own, whose pull request is
// #42. The claim of b's reviewer, reviewer-2, fails: b is held at its review for the failed claim,
// a runs on, the issue stands in implementing with no hold, and the owner's held notice names the
// task and the step, `task b, step 2`. a's implementation then moves a to its review, whose entry
// writes a's agent on the reviewer's phases row. The operator's retry of reviewer-2's claim
// releases b at its review and starts reviewer-2 again, told b's own pull request #45. A second
// failure of reviewer-2 holds b again, the owner's escalation, which names no claim, holds b for
// that reason, and a retry that names no claim while b alone is held releases it. With a's
// reviewer and b's both failed, a and b are both held and the issue stands held from the review;
// a retry that names neither task nor claim is refused TASK_REQUIRED, naming a and b, and retries
// naming a and then b release each held task and start each one's agent, told its own pull request.
//
// The fault it catches is a failed claim judged by the claim the reviewer's phases row names, which
// the entry of a's review overwrote (its control: claimFailed's fence on workerClaim, the base's
// read of the role's row, under which the second failure of reviewer-2 holds nothing).
func TestAFailedClaimHoldsItsTaskAndTheOtherGoesOn(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := definingAgents(returnEngine())
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-2", "reviewer-2"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		for _, task := range []string{"b", "a"} {
			if _, err := record.NewStore().AssignTaskBranch(t.Context(), tx, root.Key, root.Generation, task); err != nil {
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
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || issue.Hold == nil || *issue.Hold != (record.Hold{From: phase.Reviewing}) {
		t.Fatalf("%s with a and b held stands in %s (hold %+v), want held from reviewing: no task runs", root.Key, issue.Phase, issue.Hold)
	}

	// With both a and b held, a retry naming neither task nor claim is refused TASK_REQUIRED,
	// changing nothing; then naming a and b releases each one and starts its own agent.
	const lastRetry = "try both again"
	mustRefuse(t, "a retry naming neither task nor claim",
		apply("retry-none", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Reason: lastRetry}),
		"TASK_REQUIRED", "tasks a, b of LEGION-208 each stand at held: name the task with task.")
	tasks = tasksOf(t, pool, engine, root.Key)
	assertHeld(t, tasks, "a", stepPlace(2), "")
	assertHeld(t, tasks, "b", stepPlace(2), "")

	mustTake(t, "the retry of a", apply("retry-a", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Reason: lastRetry, Task: "a"}))
	tasks = tasksOf(t, pool, engine, root.Key)
	assertRuns(t, tasks, "a", stepPlace(2))
	assertHeld(t, tasks, "b", stepPlace(2), "")
	mustTake(t, "the retry of b", apply("retry-b", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Reason: lastRetry, Task: "b"}))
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

// An issue held at the release before tasks were held goes on as it did: an issue of one task,
// `implementer tester reviewer`, held from testing, whose task stands at its tester's step, is
// retried by its owner with no claim named. The retry restarts the tester, the issue stands in
// testing with no hold, and its task runs at step 2 with no hold reason, whether the store holds
// the task running beside the issue's hold, as the release before wrote it, or held, as the
// upgrade writes it (store migration 20261129171703_task_held: the row is seeded as that
// migration's backfill leaves it, through record.Store.HoldTask, since this package's database is
// migrated before any row is written).
//
// The fault it catches is a retry that releases the issue and leaves its task held, so that no
// path that resumes work reaches the step again (its control: retryPhase without the release of
// the task, which leaves the held task held), and a reading of the issue held at the release that
// takes its phase from its running task and leaves the issue's hold (its control: scopeStanding
// without its first reading, under which the retry finds no held task and the issue stays held).
func TestAnIssueHeldAtTheReleaseIsRetriedAsBefore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		held bool
	}{{"its task running", false}, {"its task held", true}} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Testing)
			holdFrom(t, pool, root.Key, phase.Testing)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
			forgeTaskPlace(t, pool, root.Key, root.Generation, stepPlace(2))
			if tc.held {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return record.NewStore().HoldTask(t.Context(), tx, root.Key, root.Generation, "a", "")
				})
			}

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
}

// A failed claim of the one task of a plan of one holds that task, as it holds one task of
// several, and its issue with it, since no other task runs: task a, `implementer reviewer`, at its
// review. The claim of its reviewer fails: a is held at its review for the failed claim, and the
// issue stands held from reviewing. The owner's held notice names no task, since the plan holds no
// choice of them (heldSummary): its summary is empty, as a run with no plan rows says. The
// operator's retry of the reviewer's claim releases a at its review and starts its reviewer's agent
// again, told the issue's pull request #42; after a second failure an escalation holds it for that
// reason, and its held notice names no task either; and a retry that names no claim releases the
// one held task.
//
// The fault it catches is a held notice of a plan of one task that names the task, which a plan of
// one never did (its control: textNamesTask true for every plan with rows, so each summary reads
// `task a, step 2`).
func TestAFailedClaimOfThePlansOneTaskHoldsItsTaskAndNamesNone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)})
	apply := applyFacts(t, pool, engine)

	mustTake(t, "the failure of a's reviewer", apply("reviewer-failed", failedClaimOf(t, root.Key, claim.RoleReviewer, "reviewer")))

	assertHeld(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2), "")
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || issue.Hold == nil || *issue.Hold != (record.Hold{From: phase.Reviewing}) {
		t.Fatalf("%s after a's reviewer failed stands in %s (hold %+v), want held from reviewing: no task runs", root.Key, issue.Phase, issue.Hold)
	}
	held := noticesOfKind(t, pool, root.Key, "held")
	if len(held) != 1 || held[0].Role != claim.RoleReviewer || held[0].Phase != phase.Reviewing || held[0].Summary != "" || held[0].Reason != "" {
		t.Fatalf("the held notices of %s = %+v, want one of the reviewer's hold from reviewing with no summary and no reason", root.Key, held)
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
		last.Summary != "" || held[1].Summary != "" {
		t.Fatalf("the held notices of %s = %+v, want three, the last the escalation from reviewing for %q, and no summary in any", root.Key, held, "a keeps failing")
	}

	mustTake(t, "the retry of the one held task", apply("retry-the-held", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision}))
	assertRuns(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Reviewing || issue.Hold != nil {
		t.Fatalf("%s after the retry of the one held task stands in %s (hold %+v), want reviewing with no hold", root.Key, issue.Phase, issue.Hold)
	}
}

// A later version of the plan of an issue held at the release by a failed claim is judged as the
// release before judged it: LEGION-208, of one task, `implementer tester reviewer`, held from
// testing, its task at its tester's step held as the upgrade leaves the running task of an issue
// held then (store migration 20261129171703_task_held: held, with the issue's hold reason, none for
// a failed claim; seeded through record.Store.HoldTask, since this package's database is migrated
// before any row is written). A version that changes the task's steps is refused, naming the task,
// as the release before refused it for the task it held running beside the issue's hold, and
// writes nothing. The owner's retry then releases the hold, and the task goes on at its step, the
// tester started again.
//
// The fault it catches is a held task read as one that does not run, whose steps a version may
// change (its control: compareVersion refusing a change of a running task alone, under which Legion
// takes the version).
func TestAVersionThatChangesTheTaskOfAnIssueHeldAtTheReleaseIsRefusedAsBefore(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Testing)
	holdFrom(t, pool, root.Key, phase.Testing)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
	forgeTaskPlace(t, pool, root.Key, root.Generation, stepPlace(2))
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().HoldTask(t.Context(), tx, root.Key, root.Generation, "a", "")
	})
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
// both, waits.
func heldReview(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	seedTasks(t, pool, key, generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-2", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().HoldTask(t.Context(), tx, key, generation, "b", "")
	})
}

// A held task's step is among its issue's running steps, held (record.RunningStep.Held), and no
// reader of the steps that take work reads it (OpenStepsOf): task a runs at its implementer's step
// and task b stands held at its reviewer's, each step its own agent's, and c, which needs both,
// waits (heldReview). The ready of the reviewer's claim, up between turns with nothing pending, is
// given no task, since no open step is the reviewer's (readyStep); and a CI settlement of the
// issue's pull request wakes a's released implementer and not b's released reviewer
// (settlementWaker).
//
// The fault it catches is a held step read as one that takes work (its control: OpenStepsOf keeping
// held steps, under which the ready queues the reviewer's start and the settlement wakes the
// reviewer).
func TestAHeldTasksStepTakesNoWork(t *testing.T) {
	t.Parallel()
	t.Run("the ready of its worker is given no task", func(t *testing.T) {
		pool := migratedPool(t)
		engine := definingAgents(returnEngine())
		root := stepRoot(t, pool, phase.Implementing)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		heldReview(t, pool, root.Key, root.Generation)
		seedPhaseWorker(t, pool, root.Key, claim.RoleReviewer, "")
		if issue := issueOf(t, pool, engine, root.Key); !slices.ContainsFunc(issue.Running, func(step record.RunningStep) bool {
			return step.Task == "b" && step.Role == claim.RoleReviewer && step.Held
		}) {
			t.Fatalf("premise: the running steps of %s = %+v, want b's reviewer's step among them, held", root.Key, issue.Running)
		}

		if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "supervise:reviewer:2:ready",
			intake.ClaimReady{Issue: root.Key, Role: claim.RoleReviewer, Launch: 2}, engine, admissionStub{}); err != nil {
			t.Fatalf("apply the reviewer's ready: %v", err)
		}

		if starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); len(starts) != 0 {
			t.Fatalf("the ready of the reviewer queued the starts %+v, want none: b's step is held", starts)
		}
	})

	t.Run("a CI settlement wakes the running task's agent alone", func(t *testing.T) {
		rig := newWakeRig(t)
		heldReview(t, rig.pool, "LEGION-208", wakeIssueGeneration)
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
