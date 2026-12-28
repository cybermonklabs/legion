package workflow

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const requirementOne = "dispatch://ACME-1/spec#b-r1"

func TestARunningTasksParentIsReadFromTheFactAndAStaleReadIsRefused(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	apply := applyFacts(t, pool, engine)
	root := stepRoot(t, pool, phase.Admitted)
	key, gen := root.Key, root.Generation
	first := givenTask(t, "Build the widget.", "implementer", "tester", "reviewer")
	first.ParentRef = requirementOne
	version1 := ownersPlan(t, key, gen, 1, first)
	mustTake(t, "version 1", apply(planID(key, gen, 1), version1))
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})

	before := planStandingOf(t, pool, engine, key, gen)
	if task := before.task(t); task.State != record.TaskRunning {
		t.Fatalf("task a after its gate opened = %+v, want it running", task)
	}
	second := givenTask(t, "Build the widget, and its manual.", "implementer", "tester", "reviewer")
	second.ParentRef = requirementOne
	version2 := ownersPlan(t, key, gen, 2, second)
	read := map[string]plan.Plan{documentKey(key, planArtifact, 1): version1.Plan}
	if version2.Held = heldAsRead(t, pool, read, version2).(intake.PlanGiven).Held; !reflect.DeepEqual(version2.Held,
		intake.HeldPlan{ArtifactID: planArtifact, Version: 1, Tasks: []intake.HeldBlock{{ID: "a", ParentRef: requirementOne}}}) {
		t.Fatalf("the read of the plan in force before version 2 = %+v, want version 1 with a under %s", version2.Held, requirementOne)
	}
	mustTake(t, "version 2, the same parent and a new text", apply(planID(key, gen, 2), version2))

	after := planStandingOf(t, pool, engine, key, gen)
	task, was := after.task(t), before.task(t)
	if task.State != record.TaskRunning || task.Place != was.Place || !sameReturnCounts(task.Counts, was.Counts) {
		t.Fatalf("task a after version 2 = %+v, want it running at %+v with its counts as they were", task, was.Place)
	}
	if task.BlockText != second.Text {
		t.Fatalf("task a after version 2 holds the text %q, want version 2's %q", task.BlockText, second.Text)
	}
	if !reflect.DeepEqual(after.plan.Steps, before.plan.Steps) || !reflect.DeepEqual(after.versions, []string{"1 owner", "2 owner"}) {
		t.Fatalf("after version 2 the steps are %+v and the versions %v, want the steps as they were and versions 1 and 2", after.plan.Steps, after.versions)
	}

	moved := givenTask(t, second.Text, "implementer", "tester", "reviewer")
	moved.ParentRef = "dispatch://ACME-1/spec#b-r2"
	id := planID(key, gen, 3)
	reason := plan.RunningTaskChanged("a").Reason
	assertPlanRefusal(t, pool, engine, key, gen, id, apply(id, ownersPlan(t, key, gen, 3, moved)), &intake.Refusal{Status: 409, Code: "PLAN_REFUSED",
		Message: "Legion refused this plan and recorded nothing: " + reason, Reasons: []plan.Refusal{{Task: "a", Reason: reason}}}, after)

	stale := ownersPlan(t, key, gen, 3, moved)
	stale.Held = version2.Held
	inForce := record.PlanVersion{ArtifactID: planArtifact, Version: 2}
	changed := intake.HeldPlanChanged(key, stale.Held, inForce)
	assertPlanRefusal(t, pool, engine, key, gen, id, apply(id, stale), &intake.Refusal{Status: 409, Code: "PLAN_REFUSED",
		Message: "Legion refused this plan and recorded nothing: " + changed.Reason, Reasons: []plan.Refusal{changed}}, after)
}
