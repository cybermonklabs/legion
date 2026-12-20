package workflow

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The plan node written at the gate's opening of a run that takes task attestations carries the
// attesters that run's completions will require: the run's start writes its mode before the node
// is written (arrive's markRunStarted, then writePlanOn), so the node reads it. In the plan a
// `implementer reviewer` and b `tester`, b needing a, a is attested by its own reviewer and b's
// tester, and b by no step. A run of legacy mode writes none (TestThePlanNodeHoldsEachTask).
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

// The plan node carries each task's attesters as the run's stored plan answers them
// (record.StoredPlan.PlanAttesters), every task of the node with a list of its own, [] for a task
// no step attests in a run that takes task attestations. A run that takes none, or has no stored
// plan, writes no attesters, which Dispatch reads as not recorded and its check refuses: an empty
// list there would read as none required and let its pull requests through with no attestation.
// The lists are copies, so a later change to one never reaches another.
func TestThePlanNodeCarriesEachTasksAttesters(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "LEGION-208", Generation: 1}
	node := record.PlanRecord{ID: PlanID(issue.Key, issue.Generation), Generation: 1, Source: record.PlanSourceDefault,
		Tasks: []record.PlanRecordTask{{ID: "a", Steps: []string{"implementer", "reviewer"}}, {ID: "c", Steps: []string{"tester"}}}}
	stored := &record.StoredPlan{TaskAttestations: true, Tasks: []record.PlanTask{{Task: "a"}, {Task: "c", Needs: []string{"a"}}},
		Steps: map[string][]record.PlanStep{
			"a": {{Position: 1, Role: "implementer", Type: "implementation"}, {Position: 2, Role: "reviewer", Type: "review"}},
			"c": {{Position: 1, Role: "tester", Type: "testing"}},
		}}

	written := withAttesters(node, stored)
	want := [][]record.PlanAttester{{{Task: "a", Place: 2}, {Task: "c", Place: 1}}, {}}
	for i, task := range written.Tasks {
		if task.Attesters == nil || !reflect.DeepEqual(*task.Attesters, want[i]) {
			t.Fatalf("task %s of the node carries attesters %v, want %v", task.ID, task.Attesters, want[i])
		}
	}
	(*written.Tasks[0].Attesters)[0].Place = 9
	if again := withAttesters(node, stored); (*again.Tasks[0].Attesters)[0].Place != 2 {
		t.Fatalf("a change to one node's attesters reached the next: %v", *again.Tasks[0].Attesters)
	}

	legacy := *stored
	legacy.TaskAttestations = false
	for _, plan := range []*record.StoredPlan{&legacy, nil} {
		for _, task := range withAttesters(node, plan).Tasks {
			if task.Attesters != nil {
				t.Errorf("task %s of a run that takes no task attestations (stored plan %v) carries attesters %v, want none, not recorded",
					task.ID, plan != nil, *task.Attesters)
			}
		}
	}
}
