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
	"github.com/sjawhar/legion/daemon/internal/store"
)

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

// An issue held at the upgrade goes on from its hold: an issue of one task, `implementer tester
// reviewer`, held from testing, whose task stands at its tester's step, is retried by its owner
// with no claim named. The retry restarts the tester, the issue stands in testing with no hold,
// and its task runs at step 2 with no hold reason, whether the store holds the task running beside
// the issue's hold, as the release before wrote it, or held, as the upgrade writes it (store
// migration 20261204000100_task_held: the row is seeded as that migration's backfill leaves it,
// through record.Store.HoldTask, since this package's database is migrated before any row is
// written).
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

// A later version of the plan of an issue held at the release by a failed claim counts its
// held task as one that runs: LEGION-208, of one task, `implementer tester reviewer`, held
// from testing, its task at its tester's step held as the upgrade leaves the running task of an
// issue held then (store migration 20261204000100_task_held: held, with the issue's hold reason,
// none for a failed claim; seeded through record.Store.HoldTask, since this package's database is
// migrated before any row is written). A version that changes the task's steps is refused, naming
// the task, and writes nothing. The owner's retry then releases the hold, and the task goes on at
// its step, the tester started again.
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
// given no task, since no open step is the reviewer's (claimsOpenStep); and a CI settlement of the
// issue's pull request wakes a's released implementer and not b's released reviewer
// (settlementWakeRoles). A step the issue's hold does not hold takes work beside it: with a held
// at its implementer's step, the issue held from implementing, and b at its retro, both merging,
// b's retro is the one open step, and a promotion of the implementer starts on b (PromotedScope).
//
// The fault it catches is a held step read as one that takes work (its control: OpenStepsOf keeping
// held steps, under which the ready queues the reviewer's start and the settlement wakes the
// reviewer), and a step beside the issue's hold read as held by it (its control: TakesWork
// answering no step while the issue holds a hold, under which no step is open and the promotion
// reaches no task while both tasks merge).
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

	t.Run("a retro beside its issue's hold takes work", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedMergingPair(t, pool, root, stepPlace(1), atRetro, false)
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().HoldTask(t.Context(), tx, root.Key, root.Generation, "a", "")
		})
		holdFrom(t, pool, root.Key, phase.Implementing)
		onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			if open := OpenStepsOf(issue); len(open) != 1 || open[0].Task != "b" || open[0].Phase != phase.Retro || open[0].Role != claim.RoleImplementer {
				t.Errorf("the steps of %s that take work = %+v, want b's retro alone: the hold from implementing holds a's step and not b's retro (running steps %+v)",
					issue.Key, open, issue.Running)
			}
			s, ok, err := engine.PromotedScope(ctx, tx, issue, record.ClaimWork{Role: claim.RoleImplementer, Task: "b"})
			if err == nil && (!ok || s.Task().String() != "b") {
				t.Errorf("a promotion of the implementer names task %q (found %t), want b, whose retro takes work", s.Task(), ok)
			}
			return err
		})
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
// and the copy of the issue read for it stands at admitted, not held, as a copy read for a task
// that waits while another task has started does (scopeStanding). The owner's stop of d an hour
// later leaves the issue held, so its hold keeps the moment it began.
//
// The fault it catches is a hold of the issue that begins at no moment, or at a write that found
// the issue held already (its controls: arrive dating only a hold it was given, which leaves the
// first hold with no time; claimFailed dating nothing, which leaves the second with no time; and
// stopTask reading the copy's phase for the phase the issue stood in, `left := s.issue.Phase` for
// `left := stood.Phase`, under which d's stop reads admitted and dates the third hold again at the
// stop).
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
		mustTake(t, "the failure of c's reviewer", applyFacts(t, pool, engine)("reviewer-failed", failedClaimOf(root.Key, claim.RoleReviewer, "c")))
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
		mustTake(t, "the failure of c's reviewer", applyFacts(t, pool, engine)("reviewer-failed", failedClaimOf(root.Key, claim.RoleReviewer, "c")))

		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "a", record.TaskStopped, stepPlace(1))
		assertHeld(t, tasks, "c", stepPlace(1), "")
		held(t, pool, root.Key, "after c's failed claim", later)
	})

	t.Run("d's stop keeps the moment the failed claims' hold of the issue began", func(t *testing.T) {
		pool, engine, root := cRuns(t)
		apply := applyFacts(t, pool, engine)
		mustTake(t, "the failure of c's reviewer", apply("reviewer-failed", failedClaimOf(root.Key, claim.RoleReviewer, "c")))
		clockReads(engine, later)
		mustTake(t, "the failure of a's implementer", apply("implementer-failed", failedClaimOf(root.Key, claim.RoleImplementer, "a")))
		tasks := tasksOf(t, pool, engine, root.Key)
		assertHeld(t, tasks, "a", stepPlace(1), "")
		assertHeld(t, tasks, "c", stepPlace(1), "")
		assertTask(t, tasks, "d", record.TaskWaiting, record.TaskPlace{})
		held(t, pool, root.Key, "after a's failed claim, with c's held", later)
		var dCopy record.Issue
		onTask(t, pool, engine, root.Key, "d", func(_ context.Context, _ pgx.Tx, s TaskScope) error {
			dCopy = s.issue
			return nil
		})
		if dCopy.Phase != phase.Admitted || dCopy.Hold != nil {
			t.Fatalf("the copy of %s read for d stands in %s with hold %+v, want admitted with no hold", root.Key, dCopy.Phase, dCopy.Hold)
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
