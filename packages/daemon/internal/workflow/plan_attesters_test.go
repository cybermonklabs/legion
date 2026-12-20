package workflow

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// The plan node carries each task's attesters as the run's stored plan answers them
// (record.StoredPlan.PlanAttesters), every task of the node with a list of its own, [] for a task
// no step attests; a run with no stored plan, whose completions attest nothing, writes [] for each.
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

	for _, task := range withAttesters(node, nil).Tasks {
		if task.Attesters == nil || len(*task.Attesters) != 0 {
			t.Errorf("task %s of a run with no stored plan carries attesters %v, want []", task.ID, task.Attesters)
		}
	}
}
