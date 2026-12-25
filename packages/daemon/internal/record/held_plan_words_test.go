package record

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func planHoldFacts(trees []string) LineFacts {
	facts := LineFacts{Lifecycles: map[string]treelifecycle.Lifecycle{}, Parents: map[string]Issue{}}
	for _, tree := range trees {
		facts.Lifecycles[tree] = treelifecycle.Lifecycle{Tree: tree, Authority: treelifecycle.AuthorityWorkflow}
	}
	return facts
}

func heldFactsOf(issues []Issue, facts LineFacts) HeldFacts {
	byKey := make(map[string]Issue, len(issues))
	for _, issue := range issues {
		byKey[issue.Key] = issue
	}
	return HeldFacts{ByKey: byKey, Live: liveRoots(issues, facts, queuedRoots(issues, facts)), Facts: facts}
}

func TestTheHeldListNamesTheChildrenOfANativeWait(t *testing.T) {
	t.Parallel()
	const parent, child, done = "LEGION-30", "LEGION-31", "LEGION-32"
	waiting := linePartIssue(parent, parent, "in_progress", phase.AwaitingChildren, parent)
	active := linePartIssue(child, parent, "in_progress", phase.Implementing, child)
	active.Parent = new(parent)
	finished := linePartIssue(done, parent, DoneStatus, phase.Done, done)
	finished.Parent = new(parent)
	issues := []Issue{waiting, active, finished}
	facts := planHoldFacts([]string{parent})
	facts.StartedParentWaits = map[string]ChildWait{parent: {Parent: parent, Open: []OpenChild{{Key: child, Status: "in_progress"}}}}
	slots := []Slot{{Issue: child, Index: 0}}
	line, dropped := Waiting(issues, slots, facts)
	got := HeldList(issues, slots, line, dropped, facts)
	want := []HeldIssue{{Issue: parent, Reason: HeldAwaitingChildren, HeldBy: []string{child}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the held list = %+v, want %+v", got, want)
	}
}

func TestAnIssueInVerifyingReadsCloseWaitsNotAtWork(t *testing.T) {
	t.Parallel()
	verifying := linePartIssue("LEGION-85", "LEGION-85", "testing", phase.Verifying, "LEGION-85")
	merging := linePartIssue("LEGION-86", "LEGION-86", "needs_review", phase.Merging, "LEGION-86")
	issues := []Issue{verifying, merging}
	held := heldFactsOf(issues, planHoldFacts([]string{"LEGION-85", "LEGION-86"}))

	if word, heldBy := HeldReasonOf(held.ByKey["LEGION-85"], held); word != HeldCloseWaits || heldBy != nil {
		t.Fatalf("HeldReasonOf(a verifying issue) = %s %v, want close_waits naming nobody", word, heldBy)
	}
	if word, _ := HeldReasonOf(held.ByKey["LEGION-86"], held); word != HeldAtWork {
		t.Fatalf("HeldReasonOf(a merging issue) = %s, want at_work", word)
	}
}

func TestTheMemberOfALabelOffRootIsHeldLabelOffNamingTheTree(t *testing.T) {
	t.Parallel()
	const root, member = "LEGION-810", "LEGION-811"
	child := Issue{Key: member, Tree: root, Parent: new(root), Project: "LEGION", Phase: phase.Admitted, Generation: 1, Status: "todo"}
	for _, tc := range []struct {
		name         string
		recorded     bool
		handedOver   bool
		wantLabelOff bool
	}{
		{"under a recorded root whose label is off", true, false, true},
		{"under a recorded root that is handed over", true, true, false},
		{"under a root the record does not hold", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			byKey := map[string]Issue{member: child}
			if tc.recorded {
				byKey[root] = Issue{Key: root, Tree: root, Project: "LEGION", Phase: phase.Admitted, Generation: 1,
					Status: "in_progress", HandedOver: tc.handedOver}
			}
			word, heldBy := HeldReasonOf(child, HeldFacts{ByKey: byKey})
			switch {
			case tc.wantLabelOff && (word != HeldLabelOff || !reflect.DeepEqual(heldBy, []string{root})):
				t.Fatalf("HeldReasonOf(%s) = %s %v, want label_off naming the tree %s", member, word, heldBy, root)
			case !tc.wantLabelOff && word == HeldLabelOff:
				t.Fatalf("HeldReasonOf(%s) = %s %v, want another word", member, word, heldBy)
			}
		})
	}
}
