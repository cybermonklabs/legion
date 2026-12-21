package workflow

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// failedClaimReleaseStamp is the stamp of 20261221061116_failed_claim_holds, the migration that
// releases at the deploy every task an earlier release held for its worker's failed claim or for
// its owner's escalation of that hold. A release that ships no such migration has none at or above
// it.
const failedClaimReleaseStamp = 20261221061116

// A task an earlier release held for its worker's failed claim, or held escalated, moves again after
// the deploy: LEGION-208 of the project's default steps, its task at step 2, the implementer's, with
// the run of that step going on, held there as claimFailed's hold wrote it (holdTask's plan_tasks
// row and putScope's copy of the issue, held from implementing), with no reason or with the
// escalation's. This release writes no such hold, so the test writes those rows as the release
// before did. After the deploy migrates the store (store.Store.Migrate, as the daemon's boot does),
// the task runs at step 2 with no hold reason, the issue stands in implementing with no hold, and
// the workflow core's loader reads the task running at place 2 with the open run of that place:
// the run the failed claim's start opened carries it (the copy's IdleCarried by OpenRunAt).
// The implementer's completion then moves it to testing and the tester's start is owed. A task its
// owner stopped is no failed claim's: it stands stopped after the deploy, its issue held for it.
//
// The fault it catches is a deploy that leaves such a task held, which no path resumes once the
// architect's retry_or_escalate and the todo's retry of a held phase are gone (its control: the
// release before this one, which ships no such migration).
func TestATaskAFailedClaimHeldMovesAgainAfterTheDeploy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		reason record.HoldReason
	}{
		{"held for its worker's failed claim", ""},
		{"held escalated", "escalated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, st := poolBelow(t, failedClaimReleaseStamp)
			engine := testEngine(config.DesignGateRootIssues, nil)
			root := stepRoot(t, pool, phase.Implementing)
			seedAt(t, pool, root, phase.Implementing)
			execSQL(t, pool, `update plan_tasks set state = 'held', hold_reason = $2 where issue = $1`, root.Key, string(tc.reason))
			execSQL(t, pool, `update issues set phase = 'held', held_from = 'implementing', hold_reason = nullif($2, '') where key = $1`, root.Key, string(tc.reason))
			if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskHeld || task.HoldReason != tc.reason || task.Place != stepPlace(2) {
				t.Fatalf("task default before the deploy = %s (%q) at %+v, want held at step 2 for %q: the case is not seeded", task.State, task.HoldReason, task.Place, tc.reason)
			}

			if _, err := st.Migrate(t.Context()); err != nil {
				t.Fatalf("deploy: %v", err)
			}

			if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskRunning || task.HoldReason != "" || task.Place != stepPlace(2) {
				t.Fatalf("task default after the deploy = %s (%q) at %+v, want running at step 2 with no hold reason", task.State, task.HoldReason, task.Place)
			}
			if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.Hold != nil {
				t.Fatalf("%s after the deploy stands in %s (hold %+v), want implementing with no hold", root.Key, issue.Phase, issue.Hold)
			}
			s := committedCoreState(t, pool, engine, root.Key)
			if i := slices.IndexFunc(s.Tasks, func(task coreworkflow.Task) bool { return task.ID == "default" }); i < 0 ||
				s.Tasks[i].State != coreworkflow.TaskRunning || s.Tasks[i].At != 2 {
				t.Fatalf("the loaded tasks after the deploy are %+v, want task default running at place 2", s.Tasks)
			}
			if !slices.ContainsFunc(s.OpenRuns, func(r coreworkflow.OpenRun) bool {
				return r.Task == "default" && r.Place == 2 && r.Generation == s.Generation
			}) {
				t.Fatalf("the loaded open runs after the deploy are %+v, want the run of place 2 of task default at generation %d", s.OpenRuns, s.Generation)
			}

			stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
			assertPhase(t, pool, phase.Testing)
			if starts := roleStartsOf(t, pool, root.Key, claim.RoleTester); len(starts) != 1 {
				t.Fatalf("the tester's starts after the implementer's completion = %+v, want one owed", starts)
			}
		})
	}
	// Of a plan of several tasks, task a is held at its review for its reviewer's failed claim and
	// task b, beside it, its owner stopped at its implementer's step, so the issue's copy stands held
	// from implementing for b's stop, the task first by the order of the line. After the deploy a
	// runs at its review, b stays stopped, and the issue stands in reviewing with no hold: a task of
	// it runs.
	t.Run("one task of several, beside a stopped task", func(t *testing.T) {
		t.Parallel()
		pool, st := poolBelow(t, failedClaimReleaseStamp)
		engine := testEngine(config.DesignGateRootIssues, nil)
		root := stepRoot(t, pool, phase.Implementing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-2", "reviewer-2"}, state: record.TaskRunning, place: stepPlace(1)})
		execSQL(t, pool, `update plan_tasks set state = 'held', hold_reason = '' where issue = $1 and task = 'a'`, root.Key)
		execSQL(t, pool, `update plan_tasks set state = 'stopped', stopped_reason = 'task b of LEGION-208 was stopped by its owner' where issue = $1 and task = 'b'`, root.Key)
		execSQL(t, pool, `update issues set phase = 'held', held_from = 'implementing', hold_reason = 'task-stopped' where key = $1`, root.Key)

		if _, err := st.Migrate(t.Context()); err != nil {
			t.Fatalf("deploy: %v", err)
		}

		tasks := tasksOf(t, pool, engine, root.Key)
		assertRuns(t, tasks, "a", stepPlace(2))
		assertTask(t, tasks, "b", record.TaskStopped, stepPlace(1))
		if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Reviewing || issue.Hold != nil {
			t.Fatalf("%s after the deploy stands in %s (hold %+v), want reviewing with no hold: task a runs", root.Key, issue.Phase, issue.Hold)
		}
	})
	// Of a plan of two tasks, task a is held at no act with its hold's origin unknown and task b is
	// held at its retro for its children. The deploy releases a, which then waits at no act for its
	// first act, and 20261221061117_children_holds, after it, releases b to run at its retro, so the
	// issue stands in retro with no hold.
	t.Run("an unknown-origin hold beside a parent held for children", func(t *testing.T) {
		t.Parallel()
		pool, st := poolBelow(t, failedClaimReleaseStamp)
		engine := testEngine(config.DesignGateRootIssues, nil)
		root := stepRoot(t, pool, phase.Retro)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskWaiting},
			planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceRetro}})
		execSQL(t, pool, `update plan_tasks set state = 'held', hold_origin_unknown = true where issue = $1 and task = 'a'`, root.Key)
		execSQL(t, pool, `update plan_tasks set state = 'held', hold_reason = 'children' where issue = $1 and task = 'b'`, root.Key)
		execSQL(t, pool, `update issues set phase = 'held', held_from = null, hold_reason = null where key = $1`, root.Key)

		if _, err := st.Migrate(t.Context()); err != nil {
			t.Fatalf("deploy: %v", err)
		}
		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "a", record.TaskWaiting, record.TaskPlace{})
		assertRuns(t, tasks, "b", record.TaskPlace{Kind: record.PlaceRetro})
		if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Retro || issue.Hold != nil {
			t.Fatalf("%s after the deploy stands in %s (hold %+v), want retro with no hold", root.Key, issue.Phase, issue.Hold)
		}
	})
	t.Run("the control: a task its owner stopped", func(t *testing.T) {
		t.Parallel()
		pool, st := poolBelow(t, failedClaimReleaseStamp)
		engine := testEngine(config.DesignGateRootIssues, nil)
		root := stepRoot(t, pool, phase.Implementing)
		seedAt(t, pool, root, phase.Implementing)
		stopped := issueRecord(t, pool, root.Key)
		stopped.Hold = &record.Hold{From: phase.Implementing, Reason: record.HoldTaskStopped}
		seedAt(t, pool, *stopped, phase.Held)

		if _, err := st.Migrate(t.Context()); err != nil {
			t.Fatalf("deploy: %v", err)
		}

		if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskStopped || task.Place != stepPlace(2) {
			t.Fatalf("task default after the deploy = %s at %+v, want stopped at step 2", task.State, task.Place)
		}
		if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || !record.HeldFor(issue, record.HoldTaskStopped) {
			t.Fatalf("%s after the deploy stands in %s (hold %+v), want held for its stopped task", root.Key, issue.Phase, issue.Hold)
		}
	})
}
