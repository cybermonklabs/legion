package workflow

import (
	"context"
	"reflect"
	"slices"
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

// The failure of one task's agent is that task's alone, and the operator's retry of a claim
// restarts the step its own task runs: task a implements and task b is at its review, each step
// its own agent's, and c, which needs both, waits; b took a branch of its own, whose pull request
// is #45, and a the issue's own, whose pull request is #42. a's implementation then moves a to its
// review, whose entry makes the reviewer's phases row run a's step. The failure of b's reviewer,
// reviewer-2, holds nothing (Engine.claimFailed, the workflow core's worker_lost): both tasks run
// on at their reviews, the issue stands in reviewing with no hold, and a's reviewer is started
// nothing. The operator's retry of reviewer-2's claim sends b's entry again to reviewer-2, told b's
// own pull request #45, and the retry of a's reviewer sends a's entry again, told #42.
//
// The fault it catches is a failure or a retry judged by the claim the reviewer's phases row
// names, which runs whichever task's review entered last and names the reviewer's own claim while
// no completion wrote one.
func TestAFailedClaimIsItsOwnTasksAndARetryRestartsItsOwnTasksStep(t *testing.T) {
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
	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
	tasks := tasksOf(t, pool, engine, root.Key)
	assertRuns(t, tasks, "a", stepPlace(2))
	assertRuns(t, tasks, "b", stepPlace(2))
	apply := applyFacts(t, pool, engine)
	reviewer := agentClaim(t, root.Key, "reviewer")

	outboxRan(t, pool)
	mustTake(t, "the failure of b's reviewer", apply("reviewer-2-failed", failedClaimOf(t, root.Key, claim.RoleReviewer, "reviewer-2")))
	tasks = tasksOf(t, pool, engine, root.Key)
	assertRuns(t, tasks, "a", stepPlace(2))
	assertRuns(t, tasks, "b", stepPlace(2))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Reviewing || issue.Hold != nil {
		t.Fatalf("%s after the failure of b's reviewer stands in %s (hold %+v), want reviewing with no hold: a failure holds nothing", root.Key, issue.Phase, issue.Hold)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); slices.ContainsFunc(starts, func(start record.SuperviseRequest) bool {
		return startClaim(t, root.Key, start) == reviewer
	}) {
		t.Fatalf("the failure of b's reviewer queued the reviewer's starts %+v, want none of a's reviewer", starts)
	}

	outboxRan(t, pool)
	mustTake(t, "the operator's retry of b's reviewer", apply("retry-reviewer-2",
		intake.RestartPhase{Issue: root.Key, Role: claim.RoleReviewer, Claim: agentClaim(t, root.Key, "reviewer-2")}))
	if retries := startsIn(t, pool, root.Key, claim.RoleReviewer, phase.Reviewing); len(retries) != 1 || !retriedBy(t, retries, root.Key, "reviewer-2", "45") {
		t.Fatalf("the reviewer's starts of %s in reviewing = %+v, want the one retry of b's agent reviewer-2, naming b's own pull request #45", root.Key, retries)
	}

	outboxRan(t, pool)
	mustTake(t, "the operator's retry of a's reviewer", apply("retry-reviewer",
		intake.RestartPhase{Issue: root.Key, Role: claim.RoleReviewer, Claim: reviewer}))
	if retries := startsIn(t, pool, root.Key, claim.RoleReviewer, phase.Reviewing); len(retries) != 1 || !retriedBy(t, retries, root.Key, "reviewer", "42") {
		t.Fatalf("the reviewer's starts of %s in reviewing = %+v, want the one retry of a's agent reviewer, naming the issue's pull request #42", root.Key, retries)
	}
	tasks = tasksOf(t, pool, engine, root.Key)
	assertRuns(t, tasks, "a", stepPlace(2))
	assertRuns(t, tasks, "b", stepPlace(2))
}

// An issue held at an earlier upgrade derives its hold from its task: an issue of one task,
// `implementer tester reviewer`, held from testing, whose task stands held at its tester's step as
// that upgrade writes it (store migration 20261204000100_task_held: held, with the issue's hold
// reason, none for a failed claim; seeded through recordtest.Seed's hold over the plan the test
// writes first), derives held from testing for that empty reason. Store migration
// 20261221162813_obsolete_holds turns such a row into an ordinary start
// (TestHeldEntryRecoveryThroughMigration).
func TestAnIssueHeldAtTheReleaseDerivesItsHoldFromItsTask(t *testing.T) {
	t.Parallel()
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
		t.Fatalf("%s derives to %s (hold %+v), want held from testing for the migrated failed claim's empty reason", root.Key, at, hold)
	}
}

// The failure of the reviewer of a plan's only task holds nothing, as on a plan of several
// (Engine.claimFailed, the workflow core's worker_lost): task a, `implementer reviewer`, runs at
// its review on its agent's claim, and after the reviewer's failure a runs on there and the issue
// stands in reviewing with no hold. The operator's retry of the reviewer's claim sends a's entry
// again, told the issue's pull request #42, and leaves the issue where it stood.
//
// The fault it catches is the failure of the only task's worker held as a hold of that task, which
// holds the issue too since no other task runs.
func TestAFailedClaimOfThePlansOneTaskHoldsNothingAndItsRetryNamesThePullRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)})
	reviewer := agentClaim(t, root.Key, "reviewer")
	seedRunAt(t, pool, root.Key, root.Generation, stepPlace(2).StepPlace("a"), reviewer, record.RunEntry{Entry: 1}, stepClock, true)
	apply := applyFacts(t, pool, engine)

	mustTake(t, "the failure of a's reviewer", apply("reviewer-failed", failedClaimOf(t, root.Key, claim.RoleReviewer, "reviewer")))
	assertRuns(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Reviewing || issue.Hold != nil {
		t.Fatalf("%s after its reviewer's failure stands in %s (hold %+v), want reviewing with no hold: a failure holds nothing", root.Key, issue.Phase, issue.Hold)
	}

	outboxRan(t, pool)
	mustTake(t, "the operator's retry of a's reviewer", apply("retry-reviewer",
		intake.RestartPhase{Issue: root.Key, Role: claim.RoleReviewer, Claim: reviewer}))
	assertRuns(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Reviewing || issue.Hold != nil {
		t.Fatalf("%s after the retry of a stands in %s (hold %+v), want reviewing with no hold", root.Key, issue.Phase, issue.Hold)
	}
	if retries := startsIn(t, pool, root.Key, claim.RoleReviewer, phase.Reviewing); len(retries) != 1 || !retriedBy(t, retries, root.Key, "reviewer", "42") {
		t.Fatalf("the reviewer's starts of %s in reviewing = %+v, want the one retry of a's agent reviewer, naming the pull request #42", root.Key, retries)
	}
}

// A later version of the plan of an issue held at an earlier upgrade by a failed claim counts its
// held task as one that runs: LEGION-208, of one task, `implementer tester reviewer`, held
// from testing, its task at its tester's step held as that upgrade leaves the running task of an
// issue held then (store migration 20261204000100_task_held: held, with the issue's hold reason,
// none for a failed claim; seeded through seedAt's hold, holdFrom, over the plan the test writes
// first). A version that changes the task's steps is refused, naming the task, and writes nothing.
// No retry of such a hold remains: store migration 20261221162813_obsolete_holds turns it into an
// ordinary start (TestHeldEntryRecoveryThroughMigration).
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
		return recordtest.SeedHeldTask(t.Context(), tx, storedTaskID(t, tx, records, key, generation, "b"), "")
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

		if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "supervise", "supervise:reviewer:2:ready",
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
// heldByFailure seeds the stored failed-claim holds for these cases.
//
// The fault it catches is a hold of the issue that begins at no moment, or at a write that found
// the issue held already (its controls: arrive dating only a hold it was given, which leaves the
// first hold with no time; and stopTask reading where the stopped task stood for the phase the
// issue stood in, `left := s.at()` for `left := stood.Phase`, under which d's stop reads admitted
// and dates the third hold again at the stop).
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
		heldByFailure(t, pool, engine, root.Key, claim.RoleReviewer, "")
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
		heldByFailure(t, pool, engine, root.Key, claim.RoleReviewer, "")

		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "a", record.TaskStopped, stepPlace(1))
		assertHeld(t, tasks, "c", stepPlace(1), "")
		held(t, pool, root.Key, "after c's failed claim", later)
	})

	t.Run("d's stop keeps the moment the failed claims' hold of the issue began", func(t *testing.T) {
		pool, engine, root := cRuns(t)
		apply := applyFacts(t, pool, engine)
		heldByFailure(t, pool, engine, root.Key, claim.RoleReviewer, "")
		clockReads(engine, later)
		heldByFailure(t, pool, engine, root.Key, claim.RoleImplementer, "")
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
