package workflow

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestThePlanNodeAtTheGateOfAnAttestingRunNamesItsAttesters(t *testing.T) {
	t.Parallel()
	pool, engine := attestationPool(t), returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a"}, state: record.TaskWaiting})

	firstStep(t, pool, engine, root.Key)
	assertAttestationRun(t, pool, root.Key, root.Generation)

	nodes := planWrites(t, pool, root.Key)
	if len(nodes) != 1 || len(nodes[0].Tasks) != 2 {
		t.Fatalf("the plan nodes of %s at its gate's opening = %+v, want one node of tasks a and b", root.Key, nodes)
	}
	want := map[string][]record.PlanAttester{"a": {{Task: "a", Place: 2}, {Task: "b", Place: 1}}, "b": {}}
	for _, task := range nodes[0].Tasks {
		if task.Attesters == nil || !reflect.DeepEqual(*task.Attesters, want[task.ID]) {
			t.Errorf("task %s of the node carries attesters %v, want %v", task.ID, task.Attesters, want[task.ID])
		}
	}
}

func TestThePlanNodeCarriesEachTasksAttesters(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "LEGION-208", Generation: 1}
	stored := &record.StoredPlan{TaskAttestations: true, Tasks: []record.PlanTask{{Task: "a"}, {Task: "c", Needs: []string{"a"}}},
		Steps: map[string][]record.PlanStep{
			"a": {{Position: 1, Role: "implementer", Type: "implementation"}, {Position: 2, Role: "reviewer", Type: "review"}},
			"c": {{Position: 1, Role: "tester", Type: "testing"}},
		}}

	walks := walksOf(issue.Key, stored)
	written := planNode(issue, walks, stored)
	want := [][]record.PlanAttester{{{Task: "a", Place: 2}, {Task: "c", Place: 1}}, {}}
	if len(written.Tasks) != len(want) {
		t.Fatalf("plan node has %d tasks, want %d", len(written.Tasks), len(want))
	}
	for i, task := range written.Tasks {
		if task.Attesters == nil || !reflect.DeepEqual(*task.Attesters, want[i]) {
			t.Fatalf("task %s of the node carries attesters %v, want %v", task.ID, task.Attesters, want[i])
		}
	}
	(*written.Tasks[0].Attesters)[0].Place = 9
	again := planNode(issue, walks, stored)
	if got := again.Tasks[0].Attesters; got == nil || !reflect.DeepEqual(*got, want[0]) {
		t.Fatalf("a change to one node's attesters reached the next: %v, want %v", got, want[0])
	}

	legacy := *stored
	legacy.TaskAttestations = false
	for _, plan := range []*record.StoredPlan{&legacy, nil} {
		written := planNode(issue, walks, plan)
		if len(written.Tasks) != len(want) {
			t.Fatalf("unattested plan node has %d tasks, want %d", len(written.Tasks), len(want))
		}
		for _, task := range written.Tasks {
			if task.Attesters != nil {
				t.Errorf("task %s of a run that takes no task attestations (stored plan %v) carries attesters %v, want none, not recorded",
					task.ID, plan != nil, *task.Attesters)
			}
		}
	}
}
