package workflow

import (
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A step on an unlisted model can have an owed start but no run. Its previous run must not
// report in place of the missing entry or a different step's current run.

// openStepSubjects is the subject of each step obligation the workflow core holds open for key
// (core_live_obligations), sorted: <issue>/<task>/<place>/<role>/<entry>.
func openStepSubjects(t *testing.T, pool *pgxpool.Pool, key string) []string {
	t.Helper()
	return outboxStrings(t, pool, `select subject from core_live_obligations where core = '`+workflowcore.Name+
		`' and issue = $1 and kind = 'step' order by subject`, key)
}

// olStanding is what a refused completion must leave as it found: the issue, its tasks, the step
// obligations the core holds open for it, and the number of outbox rows.
type olStanding struct {
	issue  record.Issue
	tasks  map[string]record.PlanTask
	owed   []string
	outbox int
}

func olStandingOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) olStanding {
	t.Helper()
	return olStanding{issue: issueOf(t, pool, engine, key), tasks: tasksOf(t, pool, engine, key),
		owed: openStepSubjects(t, pool, key), outbox: outboxRows(t, pool)}
}

// stepDone is role's completion of task's step of key at generation 1 on claim, of entry, with
// verdict and summary at stepHead, naming returnTo (0 for none), as the route hands it to the
// engine: the route gives a completion the task of its claim's open run, else its latest run
// (internal/api's completingTask).
func stepDone(key string, role claim.Role, by claim.Token, task string, entry int64, verdict, summary string, returnTo int) intake.HandoffComplete {
	return intake.HandoffComplete{Generation: 1, Issue: key, Role: role, Claim: by, Task: task, Entry: entry, Summary: summary,
		Commit: stepHead, Verdict: verdict, HandoffVersion: 1, ReturnTo: returnTo}
}

// The linter returns the task to the checker after the deployment drops the checker's model.
// The checker has no run of the new entry, so its previous entry cannot complete it.
func TestACompletionAtAPlaceItsTaskReturnedToIsRefusedAsSuperseded(t *testing.T) {
	t.Parallel()
	for _, lost := range []bool{true, false} {
		name := "the model is no longer listed"
		if !lost {
			name = "control: the model is still listed"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			defined := listingModels("m-a", "m-b")
			root := stepRoot(t, pool, phase.Implementing)
			key := root.Key
			seedStepsAt(t, pool, key, root.Generation, 1, map[string]string{"checker": "testing", "linter": "testing"}, "implementer", "checker", "linter")
			loseCheckersModel(t, pool, key)
			stepReportsAt(t, pool, defined, key, claim.RoleImplementer, "built", "impl-1", stepRootHead)
			checkerClaim := wakeTokenOf(t, key, deploymentChecker)
			first := taskRoleRun(t, pool, defined, key, "a", deploymentChecker).Entry.Entry
			mustTake(t, "the checker's pass", complete(t, pool, defined, "checker-pass",
				stepDone(key, deploymentChecker, checkerClaim, "a", first, "pass", "Checked.", 0)))
			assertWalksAt(t, pool, defined, key, phase.Step, stepPlace(3))

			engine := listingModels("m-a", "m-b")
			if lost {
				engine = lostChecker()
			}
			rebooted(t, pool)
			applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})
			if task := taskOf(t, pool, engine, key); task.State != record.TaskRunning || task.Place != stepPlace(3) || task.StoppedReason != "" {
				t.Fatalf("task a after the boot = %s at %+v stopped for %q, want it running at step 3: its lost step is behind its place",
					task.State, task.Place, task.StoppedReason)
			}

			checkers := len(roleStartsOf(t, pool, key, deploymentChecker))
			linted := taskRoleRun(t, pool, engine, key, "a", "linter").Entry.Entry
			mustTake(t, "the linter's fail naming step 2", complete(t, pool, engine, "linter-fail",
				stepDone(key, "linter", wakeTokenOf(t, key, "linter"), "a", linted, "fail", "Lint failed.", 2)))
			second := first + 1
			owedAt2 := fmt.Sprintf("%s/a/2/checker/%d", key, second)
			if lost {
				assertStartRefused(t, pool, engine, key, deploymentChecker, 2, checkers, checkerRefused(2))
				if run := taskRoleRun(t, pool, engine, key, "a", deploymentChecker); run.Entry.Entry != first {
					t.Fatalf("the checker's run at step 2 after the refused start is of entry %d, want %d: the record holds no run of entry %d",
						run.Entry.Entry, first, second)
				}
			} else if starts := roleStartsOf(t, pool, key, deploymentChecker); len(starts) != checkers+1 {
				t.Fatalf("the linter's fail started the checker %d times, want once", len(starts)-checkers)
			}
			if owed := openStepSubjects(t, pool, key); !slices.Equal(owed, []string{owedAt2}) {
				t.Fatalf("the open step obligations after the return = %q, want the checker's start of entry %d alone, %q", owed, second, owedAt2)
			}

			// The checker's claim completes again: in the lost case its only run at step 2 is of entry
			// 1, the run the owed start of entry 2 supersedes; in the control its current run is of
			// entry 2.
			entry := first
			if !lost {
				entry = second
			}
			before := olStandingOf(t, pool, engine, key)
			result := complete(t, pool, engine, "checker-pass-again", stepDone(key, deploymentChecker, checkerClaim, "a", entry, "pass", "Checked again.", 0))
			after := olStandingOf(t, pool, engine, key)
			if !lost {
				mustTake(t, "the current run's completion", result)
				assertWalksAt(t, pool, engine, key, phase.Step, stepPlace(3))
				nextLinter := fmt.Sprintf("%s/a/3/linter/%d", key, linted+1)
				if !slices.Equal(after.owed, []string{nextLinter}) {
					t.Fatalf("the open step obligations after the current run's completion = %q, want the linter's next start alone, %q", after.owed, nextLinter)
				}
				return
			}
			want := fmt.Sprintf("%s owes the checker's step of phase step a start at entry %d, above the entry %d of the run this completion is "+
				"read against: that run is superseded, and the start that supersedes it has not run, so this completion reports no step that "+
				"stands. Nothing was recorded; end this turn without completing and tell the architect", key, second, first)
			if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "HANDOFF_RUN_SUPERSEDED" || result.Refusal.Message != want ||
				!result.Unspent || processed(t, pool, "checker-pass-again") {
				t.Fatalf("the checker's completion of entry %d = %+v (refusal %+v), processed %t; task a then at %+v, open step obligations %q; "+
					"want 409 HANDOFF_RUN_SUPERSEDED %q, unspent", entry, result, result.Refusal, processed(t, pool, "checker-pass-again"),
					after.tasks["a"].Place, after.owed, want)
			}
			if !reflect.DeepEqual(after, before) {
				t.Fatalf("the refused completion changed %s:\n before %+v\n after  %+v", key, before, after)
			}
			if a := after.tasks["a"]; a.State != record.TaskRunning || a.Place != stepPlace(2) || !slices.Equal(after.owed, []string{owedAt2}) {
				t.Fatalf("after the refusal task a = %s at %+v with %q open, want it running at step 2 with %q open", a.State, a.Place, after.owed, owedAt2)
			}
		})
	}
}

// Task a's refused start of the checker must not make task b's earlier checker run current.
// The control is a held start on the same agent: c's current checker may still finish while
// d waits for it.
func TestACompletionOfAStepBehindItsTaskIsRefusedBesideAnUnlistedModelsStart(t *testing.T) {
	t.Parallel()
	t.Run("a refused start", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		defined := listingModels("m-a", "m-b")
		root := stepRoot(t, pool, phase.Admitted)
		key := root.Key
		seedSlot(t, pool, record.Slot{Issue: key, Index: 0})
		seedTasks(t, pool, key, root.Generation,
			planTask{id: "a", steps: []string{"checker", "linter"}, agents: []claim.Agent{"checker", "linter"}, state: record.TaskWaiting},
			planTask{id: "b", steps: []string{"checker", "linter"}, agents: []claim.Agent{"checker-2", "linter-2"}, state: record.TaskWaiting},
			planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
		loseCheckersModel(t, pool, key)
		firstStep(t, pool, defined, key)
		tasks := tasksOf(t, pool, defined, key)
		assertWaits(t, tasks, "a", stepPlace(1), record.StepWaitNone)
		assertWaits(t, tasks, "b", stepPlace(1), record.StepWaitNone)
		// Each run's claim is the claim the route reads a completion's task by (record.Store.RunOfClaim).
		aRun, bRun := taskRoleRun(t, pool, defined, key, "a", deploymentChecker), taskRoleRun(t, pool, defined, key, "b", deploymentChecker)
		aChecker, bChecker, aFirst, bFirst := aRun.Claim, bRun.Claim, aRun.Entry.Entry, bRun.Entry.Entry
		if aChecker == "" || aChecker == bChecker || aFirst == 0 || bFirst == 0 {
			t.Fatalf("a's checker's run = %+v and b's = %+v, want a run each, on a claim each", aRun, bRun)
		}
		mustTake(t, "a's checker's pass", complete(t, pool, defined, "a-checker-pass", stepDone(key, deploymentChecker, aChecker, "a", aFirst, "pass", "Checked a.", 0)))
		mustTake(t, "b's checker's pass", complete(t, pool, defined, "b-checker-pass", stepDone(key, deploymentChecker, bChecker, "b", bFirst, "pass", "Checked b.", 0)))
		tasks = tasksOf(t, pool, defined, key)
		assertWaits(t, tasks, "a", stepPlace(2), record.StepWaitNone)
		assertWaits(t, tasks, "b", stepPlace(2), record.StepWaitNone)

		engine := lostChecker()
		rebooted(t, pool)
		applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})
		tasks = tasksOf(t, pool, engine, key)
		assertTask(t, tasks, "a", record.TaskRunning, stepPlace(2))
		assertTask(t, tasks, "b", record.TaskRunning, stepPlace(2))

		checkers := len(roleStartsOf(t, pool, key, deploymentChecker))
		aLinter := taskRoleRun(t, pool, engine, key, "a", "linter")
		mustTake(t, "a's linter's fail naming step 1", complete(t, pool, engine, "a-linter-fail",
			stepDone(key, "linter", aLinter.Claim, "a", aLinter.Entry.Entry, "fail", "Lint of a failed.", 1)))
		assertStartRefused(t, pool, engine, key, deploymentChecker, 1, checkers, checkerRefused(1))
		aOwed := fmt.Sprintf("%s/a/1/checker/%d", key, max(aFirst, bFirst)+1)
		bLinter := fmt.Sprintf("%s/b/2/linter/%d", key, taskRoleRun(t, pool, engine, key, "b", "linter").Entry.Entry)
		if owed := openStepSubjects(t, pool, key); !slices.Equal(owed, []string{aOwed, bLinter}) {
			t.Fatalf("the open step obligations after a's return = %q, want a's refused checker start %q and b's linter's %q", owed, aOwed, bLinter)
		}
		if run := taskRoleRun(t, pool, engine, key, "a", deploymentChecker); run.Entry.Entry != aFirst {
			t.Fatalf("a's checker's run at step 1 after the refused start is of entry %d, want %d: the record holds no run of the owed start", run.Entry.Entry, aFirst)
		}
		tasks = tasksOf(t, pool, engine, key)
		assertWaits(t, tasks, "a", stepPlace(1), record.StepWaitNone)
		assertWaits(t, tasks, "b", stepPlace(2), record.StepWaitNone)

		before := olStandingOf(t, pool, engine, key)
		result := complete(t, pool, engine, "b-checker-again", stepDone(key, deploymentChecker, bChecker, "b", bFirst, "pass", "Checked b again.", 0))
		after := olStandingOf(t, pool, engine, key)
		const notCurrentStep = "the checker's completion is not of the run of step 2 of task b of LEGION-208, where the task stands; " +
			"this completion changed nothing: end this turn without completing; the daemon sends you any next task itself"
		if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "HANDOFF_NOT_CURRENT_STEP" ||
			result.Refusal.Message != notCurrentStep || !result.Unspent || processed(t, pool, "b-checker-again") {
			t.Fatalf("b's checker's completion again = %+v (refusal %+v), processed %t; task b then %s at %+v, open step obligations %q; "+
				"want 409 HANDOFF_NOT_CURRENT_STEP %q, unspent", result, result.Refusal, processed(t, pool, "b-checker-again"),
				after.tasks["b"].State, after.tasks["b"].Place, after.owed, notCurrentStep)
		}
		if !reflect.DeepEqual(after, before) {
			t.Fatalf("the refused completion changed %s:\n before %+v\n after  %+v", key, before, after)
		}
		assertWaits(t, after.tasks, "b", stepPlace(2), record.StepWaitNone)
		assertWaits(t, after.tasks, "a", stepPlace(1), record.StepWaitNone)
		if !slices.Contains(after.owed, aOwed) {
			t.Fatalf("the open step obligations after the refusal = %q, want a's owed checker start %q still open", after.owed, aOwed)
		}
	})
	t.Run("control: a held start", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		key := root.Key
		seedSlot(t, pool, record.Slot{Issue: key, Index: 0})
		seedTasks(t, pool, key, root.Generation,
			planTask{id: "c", steps: []string{"checker", "linter"}, agents: []claim.Agent{"checker", "linter"}, state: record.TaskWaiting},
			planTask{id: "d", steps: []string{"checker", "linter"}, agents: []claim.Agent{"checker", "linter-2"}, state: record.TaskWaiting},
			planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"c", "d"}, state: record.TaskWaiting})
		firstStep(t, pool, engine, key)
		starts := roleStartsOf(t, pool, key, deploymentChecker)
		if len(starts) != 1 || starts[0].PlanTask != "c" {
			t.Fatalf("the checker's starts = %+v, want one, c's: d's waits while c's step runs that agent", starts)
		}
		tasks := tasksOf(t, pool, engine, key)
		assertWaits(t, tasks, "c", stepPlace(1), record.StepWaitNone)
		assertWaits(t, tasks, "d", stepPlace(1), record.StepWaitAgent)

		run := taskRoleRun(t, pool, engine, key, "c", deploymentChecker)
		mustTake(t, "c's checker's pass beside d's held start", complete(t, pool, engine, "c-checker-pass",
			stepDone(key, deploymentChecker, run.Claim, "c", run.Entry.Entry, "pass", "Checked c.", 0)))
		assertTask(t, tasksOf(t, pool, engine, key), "c", record.TaskRunning, stepPlace(2))
	})
}
