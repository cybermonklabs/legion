package record

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// planHoldFacts is the facts of one pass over trees whose design gates stand open and whose
// lifecycles the workflow holds, so that nothing of a tree's own state answers before the hold
// of the issue a case reads. parents is the records above the live ones that the pass's live
// read leaves out (LineFacts.Parents), which the chain walk crosses.
func planHoldFacts(trees []string, parents ...Issue) LineFacts {
	approved := 1
	opened := time.Date(2026, 11, 17, 8, 0, 0, 0, time.UTC)
	facts := LineFacts{Lifecycles: map[string]treelifecycle.Lifecycle{}, Gates: map[string]TreeGate{}, Parents: map[string]Issue{}}
	for _, tree := range trees {
		facts.Lifecycles[tree] = treelifecycle.Lifecycle{Tree: tree, Authority: treelifecycle.AuthorityWorkflow}
		facts.Gates[tree] = TreeGate{Rows: map[DesignStep]DesignGate{DesignStepSpec: {Issue: tree, Step: DesignStepSpec,
			LatestVersion: 1, ApprovedVersion: &approved, ApprovedMark: EventMark{Seq: 7, At: opened}, EverOpened: true}}}
	}
	for _, parent := range parents {
		facts.Parents[parent.Key] = parent
	}
	return facts
}

// heldFactsOf is the facts the ladder reads over issues, built as HeldList and Waiting build
// them: the records by key, the live roots and the chain over the records the read leaves out.
func heldFactsOf(issues []Issue, facts LineFacts) HeldFacts {
	byKey := make(map[string]Issue, len(issues))
	for _, issue := range issues {
		byKey[issue.Key] = issue
	}
	return HeldFacts{ByKey: byKey, Live: liveRoots(issues, facts, queuedRoots(issues, facts)),
		Chain: chainOf(byKey, facts.Parents), Facts: facts}
}

func TestTheHeldListNamesTheChildrenOfANativeWait(t *testing.T) {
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

// A merged issue whose close waits stands in verifying, a phase no role works that keeps no slot,
// so the ladder reads its own word for it (close_waits) and names nobody, not at_work, whose
// sentence that the issue's workers run is false of it. The control is an issue in merging, which
// keeps no slot and is not held either and so reads at_work. Both stand in trees whose gates are
// open and whose lifecycles the workflow holds, so no word above answers first.
func TestAnIssueInVerifyingReadsCloseWaitsNotAtWork(t *testing.T) {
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
