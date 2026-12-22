package workflow

import (
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A role the owner's plan defines is kept with the version that defines it, and a step that names
// it is stored with the role's type, the type the plan gives it. While the task whose step names
// the role runs, a later version that gives the role as it was is taken, since the plan in force
// is compared with its roles, and one that changes only that role's prompt changes the task, so it
// is refused, naming the task, and the role as it was stays; after stop_task that version is
// taken, and the role is kept as the new version gives it. So no agent that runs gets another
// prompt.
func TestAPlansRoleIsStoredWithItsTypeAndAChangedRoleIsAChangedTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	apply := applyFacts(t, pool, engine)
	root := stepRoot(t, pool, phase.Admitted)
	key, gen := root.Key, root.Generation
	probed := givenTask(t, "Build the widget, then probe it.", "implementer", "prober")
	withProber := func(version int, prompt string) intake.PlanGiven {
		given := ownersPlan(t, key, gen, version, probed)
		given.Plan.Roles = []plan.PlanRole{{Name: "prober", Type: plan.TypeTesting, Model: "m-one", Prompt: prompt}}
		return given
	}
	prober := func(version int, prompt string) []record.PlanRole {
		return []record.PlanRole{{Issue: key, Generation: gen, Role: "prober", PlanVersion: version, Type: "testing", Model: "m-one", Prompt: prompt}}
	}

	mustTake(t, "version 1", apply(planID(key, gen, 1), withProber(1, "Probe.")))
	taken := planStandingOf(t, pool, engine, key, gen)
	if got := stepsOfTask(taken.plan, "a"); !slices.Equal(got, []string{"implementer/implementation", "prober/testing"}) {
		t.Fatalf("the steps of a = %v, want the prober's step stored with the type its plan gives it", got)
	}
	if want := prober(1, "Probe."); !reflect.DeepEqual(taken.plan.Roles, want) {
		t.Fatalf("the roles of version 1 = %+v, want %+v", taken.plan.Roles, want)
	}

	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	running := planStandingOf(t, pool, engine, key, gen)
	if task := running.task(t); task.State != record.TaskRunning {
		t.Fatalf("task a after the gate opened = %+v, want it running at the implementer", task)
	}
	mustTake(t, "version 2 with the role as it was", apply(planID(key, gen, 2), withProber(2, "Probe.")))
	kept := planStandingOf(t, pool, engine, key, gen)
	if task := kept.task(t); task.State != record.TaskRunning || task.Place != running.task(t).Place {
		t.Fatalf("task a after version 2 = %+v, want it running where it stood", task)
	}
	if want := prober(2, "Probe."); !reflect.DeepEqual(kept.plan.Roles, want) {
		t.Fatalf("the roles of version 2 = %+v, want %+v", kept.plan.Roles, want)
	}
	id := planID(key, gen, 3)
	assertPlanRefusal(t, pool, engine, key, gen, id, apply(id, withProber(3, "Probe again.")), runningRefusal(), kept)

	if result := apply("stop", ownersStop(t, root, "a")); result.Refusal != nil {
		t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
	}
	mustTake(t, "version 3 after the stop", apply(id, withProber(3, "Probe again.")))
	after := planStandingOf(t, pool, engine, key, gen)
	if want := prober(3, "Probe again."); !reflect.DeepEqual(after.plan.Roles, want) {
		t.Fatalf("the roles of version 3 = %+v, want %+v", after.plan.Roles, want)
	}
}

// A step whose role the owner's plan defines runs, and a boot leaves it running: the plan in force
// keeps the role with the version that defines it, so a deployment that holds Legion's roles alone
// stops nothing. In `implementer prober` the implementer's pass starts the prober and the task runs
// on at step 2, with no task-stopped notice; a boot of the daemon then leaves the task running and
// stops no claim.
func TestAStepOfARoleOfAPlanStartsAndABootLeavesIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	key, gen := root.Key, root.Generation
	given := ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget, then probe it.", "implementer", "prober"))
	given.Plan.Roles = []plan.PlanRole{{Name: "prober", Type: plan.TypeTesting, Prompt: "# Prober\n\nProbe the change."}}
	mustTake(t, "the plan that defines prober", applyFacts(t, pool, engine)(planID(key, gen, 1), given))
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})

	// The implementer's completion carries its real claim token, so a stop of the task, whose
	// step_stop row names that claim, would be written and read below rather than refused.
	pass := intake.HandoffComplete{Generation: gen, Issue: key, Role: claim.RoleImplementer, Claim: claim.Token(treeRoleToken(t, key, claim.RoleImplementer)),
		Summary: "built", Commit: stepCommitW, HandoffRecord: "impl-1", HandoffVersion: 1}
	ownPullRequestAt(t, pool, key, stepCommitW)
	if result := complete(t, pool, engine, "impl-1", pass); result.Refusal != nil {
		t.Fatalf("the implementer's pass was refused: %+v", result.Refusal)
	}
	if starts := roleStartsOf(t, pool, key, "prober"); len(starts) != 1 {
		t.Fatalf("the prober's starts after the implementer's pass = %+v, want one", starts)
	}
	at := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
	if task := taskOf(t, pool, engine, key); task.State != record.TaskRunning || task.Place != at {
		t.Fatalf("task a after the implementer's pass = %s at %+v (%q), want running at step 2", task.State, task.Place, task.StoppedReason)
	}
	if stopped := noticesOf(t, pool, key, "task-stopped"); len(stopped) != 0 {
		t.Fatalf("the task-stopped notices = %+v, want none: the plan defines the prober", stopped)
	}

	applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})
	if task := taskOf(t, pool, engine, key); task.State != record.TaskRunning || task.Place != at {
		t.Fatalf("task a after the boot = %s at %+v (%q), want running at step 2", task.State, task.Place, task.StoppedReason)
	}
	if stops := superviseRequests(t, pool, "step_stop"); len(stops) != 0 {
		t.Fatalf("step_stop rows after the boot = %v, want none", stops)
	}
}

// ownPullRequestAt records key's own pull request, the one on the issue's branch (stepRoot's #42),
// at head, as the daemon's read of GitHub records the implementer's push before its completion at
// head: an implementation step's pass moves its task on only while the record holds the task's own
// pull request at the pass's commit. The rest of the record, a review's decision with it, stays as
// the engine left it.
func ownPullRequestAt(t *testing.T, pool *pgxpool.Pool, key, head string) {
	t.Helper()
	records := record.NewStore()
	var pr *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		if pr, err = records.PullRequestOnBranch(t.Context(), tx, key, claim.IssueBranch(key)); err != nil || pr != nil {
			return err
		}
		// Under task branches by id (#11579) the running task works its own ref, which stepRoot's #42
		// on the issue's branch is no pull request of: the task's own is #42 on that ref.
		issue, err := records.Issue(t.Context(), tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s for its running task's branch: %v", key, err)
		}
		stored, err := records.Plan(t.Context(), tx, key, issue.Generation)
		if err != nil || stored == nil {
			return err
		}
		for _, task := range stored.Tasks {
			if task.State == record.TaskRunning && task.Branch != "" {
				if pr, err = records.PullRequestOnBranch(t.Context(), tx, key, task.Branch); err != nil || pr != nil {
					return err
				}
				pr = &record.PullRequest{Issue: key, Repo: issue.Repo, Number: 42, Branch: task.Branch, Base: "main",
					State: record.PullRequestOpen, Failing: []string{}}
				return nil
			}
		}
		return nil
	})
	if pr == nil {
		t.Fatalf("%s has no pull request of its running task recorded", key)
	}
	pr.HeadSHA = head
	seedPR(t, pool, *pr)
}
