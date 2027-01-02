package record

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

func TestTheMembersOfATreeWhoseRootRunsAsTasksTakeNoLocalDesignGateWhileAnEarlierRootsWait(t *testing.T) {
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

	if !facts.MembersEnter(tasks) || facts.MembersEnter(earlier) {
		t.Fatalf("members enter the task tree: %t, the earlier tree: %t; want only the task tree's, as neither has a design-gate row",
			facts.MembersEnter(tasks), facts.MembersEnter(earlier))
	}
	for _, issue := range issues {
		if want := issue.Key != "LEGION-11"; facts.DesignGateHolds(issue) != want {
			t.Fatalf("the design gate holds %s: %t, want %t: a root's own first phase waits on its gate, and only the earlier tree's member does",
				issue.Key, !want, want)
		}
	}
	line, held := Waiting(issues, slots, facts)
	var keys []string
	for _, entry := range line {
		keys = append(keys, entry.Issue.Key)
		if entry.Kind != LineFirstPhase {
			t.Fatalf("line entry %s is %v, want each first phase", entry.Issue.Key, entry.Kind)
		}
	}
	if want := []string{"LEGION-11"}; !slices.Equal(keys, want) {
		t.Fatalf("the line = %v, want %v: both roots' own first phases and the earlier root's child wait on closed gates", keys, want)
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
