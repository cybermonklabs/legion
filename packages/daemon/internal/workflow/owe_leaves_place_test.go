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
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// LEGION's decision of 2026-12-19 04:37:14Z, with Main's option (iii) (INFRA-6532, #10082 design
// row 3): a step whose role or model the deployment lost fails to start, and the workflow core's
// owe of it stays open with no run (Engine.refuseLostStart). A report read against a run below a
// start the core owes its task at that place and role is refused 409 HANDOFF_RUN_SUPERSEDED,
// unspent; and a completion of a task's step it no longer stands at is refused 409
// HANDOFF_NOT_CURRENT_STEP, unspent, whatever another task's start (rule 9a). These tests walk the
// two paths of #10082 on which a restart that loses a role reaches such an owe, with real facts.

// lostCheckerKeepingLinter is an engine whose deployment defines the roles these tests name but the
// checker: a restart under it loses the checker and keeps the linter.
func lostCheckerKeepingLinter() *Engine {
	engine := deploymentEngine()
	roles := deploymentRoles().Roles
	delete(roles, string(deploymentChecker))
	engine.cfg.Deployment = plan.Deployment{Roles: roles}
	return engine
}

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

// Path (a). Task a of LEGION-208 walks `implementer checker linter`: the checker's step at 2 runs
// on entry 1 and passes, and a moves on to its linter's step 3. The daemon restarts under a
// deployment that no longer defines the checker; the boot does not stop a, since its lost step is
// behind its place (Walk.lostStep). The linter then fails a back to step 2 (returnTo 2): the core
// owes the checker's start of entry 2 there, and the engine refuses that start, so the record holds
// no run of entry 2. The checker's claim then completes again, read against its latest run, a's of
// entry 1 at step 2, under a new key (the route's key is new, a's pass having risen). That
// completion is refused 409 HANDOFF_RUN_SUPERSEDED, naming both entries, and left unspent: a stays
// at step 2, the owe of entry 2 stays open with a at its place, and nothing else changes.
//
// The fault it catches is the core taking that completion at the old entry (0d2156a2): a moves on
// to step 3 while the owe of entry 2 at step 2 stays open with a away from its place. Its control,
// under a deployment that still defines the checker: the return starts the checker's entry 2, and
// that current run's completion is taken as today, a moving on and the owe of entry 2 closed.
func TestALostRolesCompletionAtAPlaceItsTaskReturnedToIsRefusedAsSuperseded(t *testing.T) {
	t.Parallel()
	for _, lost := range []bool{true, false} {
		name := "the checker lost"
		if !lost {
			name = "control: the checker still defined"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			defined := deploymentEngine()
			root := stepRoot(t, pool, phase.Implementing)
			key := root.Key
			seedStepsAt(t, pool, key, root.Generation, 1, map[string]string{"checker": "testing", "linter": "testing"}, "implementer", "checker", "linter")
			stepReports(t, pool, defined, key, claim.RoleImplementer, "built", "impl-1")
			checkerClaim := wakeTokenOf(t, key, deploymentChecker)
			first := taskRoleRun(t, pool, defined, key, "a", deploymentChecker).Entry.Entry
			mustTake(t, "the checker's pass", complete(t, pool, defined, "checker-pass",
				stepDone(key, deploymentChecker, checkerClaim, "a", first, "pass", "Checked.", 0)))
			assertWalksAt(t, pool, defined, key, phase.Step, stepPlace(3))

			// The restart: a boot under the deployment of the new process.
			engine := deploymentEngine()
			if lost {
				engine = lostCheckerKeepingLinter()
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
				assertStartRefused(t, pool, engine, key, deploymentChecker, 2,
					"step 2 names the role checker, which the deployment no longer defines; no agent starts for it until the "+
						"deployment's `roles` setting defines the role again, or the owner gives the step another role")
				if starts := roleStartsOf(t, pool, key, deploymentChecker); len(starts) != checkers {
					t.Fatalf("the linter's fail started the checker %+v, want no new start", starts[checkers:])
				}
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

// Path (b). Tasks a and b of LEGION-208 each walk `checker linter`, each on agents of its own; z
// needs both. Both checkers' steps run and pass, and both tasks stand at their linters' steps. The
// daemon restarts under a deployment that no longer defines the checker (every checker step of the
// issue is lost together, plan.go's Deployment); the boot stops neither task, since each one's lost
// step is behind its place. a's linter then fails a back to its checker's step 1 (returnTo 1): the
// core owes the checker's start there, and the engine refuses it, so a stands at step 1 with no run
// of that entry. b's checker claim, whose latest run is b's, completes again, so the route gives
// the completion to b, which stands at its linter's step with its own run. That completion is of
// b's checker's step 1, behind b, so it is of no current run of b: rule 9a refuses it
// HANDOFF_NOT_CURRENT_STEP, unspent, whatever a's start; b stays at its linter's step, and a's owe
// stays open at a's place.
//
// The fault it catches is a report of another step read as current: the checker's late completion
// is taken as b's current step's, and b moves on from its linter's step. Its control, on every
// tree, is a held start: c's checker's step runs on agent checker, d's checker's start waits for
// that agent (await_agent), and c's completion is taken and c moves on.
func TestACompletionOfAStepBehindItsTaskIsRefusedBesideALostRolesStart(t *testing.T) {
	t.Parallel()
	t.Run("a refused start", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		defined := deploymentEngine()
		root := stepRoot(t, pool, phase.Admitted)
		key := root.Key
		seedSlot(t, pool, record.Slot{Issue: key, Index: 0})
		seedTasks(t, pool, key, root.Generation,
			planTask{id: "a", steps: []string{"checker", "linter"}, agents: []claim.Agent{"checker", "linter"}, state: record.TaskWaiting},
			planTask{id: "b", steps: []string{"checker", "linter"}, agents: []claim.Agent{"checker-2", "linter-2"}, state: record.TaskWaiting},
			planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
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

		// The restart: a boot under a deployment that no longer defines the checker.
		engine := lostCheckerKeepingLinter()
		rebooted(t, pool)
		applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})
		tasks = tasksOf(t, pool, engine, key)
		assertTask(t, tasks, "a", record.TaskRunning, stepPlace(2))
		assertTask(t, tasks, "b", record.TaskRunning, stepPlace(2))

		checkers := len(roleStartsOf(t, pool, key, deploymentChecker))
		aLinter := taskRoleRun(t, pool, engine, key, "a", "linter")
		mustTake(t, "a's linter's fail naming step 1", complete(t, pool, engine, "a-linter-fail",
			stepDone(key, "linter", aLinter.Claim, "a", aLinter.Entry.Entry, "fail", "Lint of a failed.", 1)))
		if starts := roleStartsOf(t, pool, key, deploymentChecker); len(starts) != checkers {
			t.Fatalf("a's linter's fail started the checker %+v, want no new start: the deployment no longer defines it", starts[checkers:])
		}
		const why = "step 1 names the role checker, which the deployment no longer defines; no agent starts for it until the " +
			"deployment's `roles` setting defines the role again, or the owner gives the step another role"
		if errors := startErrorsOf(t, pool, key); !slices.Equal(errors, []string{why}) {
			t.Fatalf("the start errors of %s = %q, want the one refusal %q", key, errors, why)
		}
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
		engine := deploymentEngine()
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
