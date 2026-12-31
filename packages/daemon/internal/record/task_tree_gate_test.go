package record

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestATreeWhoseRootRunsAsTasksTakesNoLocalDesignGateWhileAnEarlierRootKeepsIt(t *testing.T) {
	t.Parallel()
	opened := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	tasks, earlier := "LEGION-10", "LEGION-20"
	root := func(key string) Issue {
		issue := linePartIssue(key, key, "in_progress", phase.Admitted, "A")
		issue.MovedAt = opened
		return issue
	}
	child := func(key, tree string) Issue { return linePartIssue(key, tree, "todo", phase.Admitted, "B") }
	issues := []Issue{root(tasks), child("LEGION-11", tasks), root(earlier), child("LEGION-21", earlier)}
	facts := LineFacts{
		Lifecycles: map[string]treelifecycle.Lifecycle{
			tasks:   {Tree: tasks, Authority: treelifecycle.AuthorityWorkflow},
			earlier: {Tree: earlier, Authority: treelifecycle.AuthorityWorkflow},
		},
		Gates:     map[string]TreeGate{tasks: {Steps: []DesignStep{DesignStepSpec}}, earlier: {Steps: []DesignStep{DesignStepSpec}}},
		TaskTrees: map[string]bool{tasks: true},
	}
	slots := []Slot{{Issue: tasks, Index: 0, AdmittedAt: opened}, {Issue: earlier, Index: 1, AdmittedAt: opened}}

	if facts.DesignGateHolds(tasks) || !facts.DesignGateHolds(earlier) {
		t.Fatalf("the gate holds the task tree: %t, the earlier tree: %t; want only the earlier tree held, as neither has a design-gate row",
			facts.DesignGateHolds(tasks), facts.DesignGateHolds(earlier))
	}
	line, held := Waiting(issues, slots, facts)
	var keys []string
	for _, entry := range line {
		keys = append(keys, entry.Issue.Key)
		if entry.Kind != LineFirstPhase {
			t.Fatalf("line entry %s is %v, want each first phase", entry.Issue.Key, entry.Kind)
		}
		if entry.Issue.Key == tasks && !entry.Since.Equal(opened) {
			t.Fatalf("the task root's first phase is placed at %s, want its move at %s: it has no gate opening to take", entry.Since, opened)
		}
	}
	if want := []string{tasks, "LEGION-11"}; !slices.Equal(keys, want) {
		t.Fatalf("the line = %v, want %v: the earlier root and its child wait on that root's closed gate", keys, want)
	}
	reasons := make(map[string]HeldIssue, len(held))
	for _, row := range held {
		reasons[row.Issue] = row
	}
	if got := reasons["LEGION-21"]; got.Reason != HeldDesignGate || !slices.Equal(got.HeldBy, []string{earlier}) {
		t.Fatalf("the earlier tree's child is held as %+v, want held on the design gate of %s", got, earlier)
	}
	if got := reasons["LEGION-11"]; got.Reason == HeldDesignGate {
		t.Fatalf("the task tree's child is held as %+v, want no design gate named: Dispatch's approval decides its tasks", got)
	}
}
