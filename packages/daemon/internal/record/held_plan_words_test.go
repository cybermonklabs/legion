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

// withRetroHolds is facts with the three holds on the acceptance of each parent among issues held
// before its retro put together as ReadLineFacts puts them (retroHoldsOf): over issues and the
// records above them facts carries (LineFacts.Parents), with the open Dispatch children and the
// resting roots a case gives each parent.
func withRetroHolds(facts LineFacts, issues []Issue, children map[string]ChildWait, resting map[string][]RestingRoot) LineFacts {
	facts.RetroHolds = retroHoldsOf(&passChain{issues: issues, above: facts.Parents}, RetroHeldParents(issues), children, resting)
	return facts
}

// planHeld is the record of key held from from for reason, as the workflow writes a hold: at
// the status of the last step it ran, since a hold writes no Dispatch status of its own.
func planHeld(key, tree string, parent *string, from phase.Phase, reason HoldReason) Issue {
	issue := linePartIssue(key, tree, "needs_review", phase.Held, key)
	issue.Parent = parent
	issue.Hold = &Hold{From: from, Reason: reason}
	return issue
}

// planStopped is the record of key whose tasks are each stopped, done or left, standing at stands,
// the phase of its stopped task's place, with no hold: a stop is a state of its task.
func planStopped(key, tree string, parent *string, stands phase.Phase) Issue {
	issue := linePartIssue(key, tree, "needs_review", stands, key)
	issue.Parent = parent
	issue.TasksStopped = true
	return issue
}

// planChild is the record of key beneath parent in tree, standing in stands at status.
func planChild(key, tree, parent, status string, stands phase.Phase) Issue {
	issue := linePartIssue(key, tree, status, stands, key)
	issue.Parent = &parent
	return issue
}

// The two states of an owner's plan each read a word of their own in the held list, in place of
// unclassified, which C2 calls a gap in the words (HeldUnclassified). A parent held before its
// retro for the issues beneath it (HoldForChildren) reads children_before_retro and names each of
// them whose work has still to happen (WorkBeneath, over the chain the pass walks, so a grandchild
// under a child already done is named and an issue beside the parent is not). An issue whose
// tasks are each stopped, done or left (Issue.TasksStopped) reads tasks_stopped wherever its
// stopped task stands, a phase whose running task keeps a slot among them, and names nobody.
//
// The controls read unclassified, as each reads it today: a hold of any other reason — a failed
// claim, which is the only hold an issue with no plan rows has, and an escalation. A word above
// the two that is true of the issue still answers first.
func TestEachHoldOfAPlanReadsItsOwnHeldWord(t *testing.T) {
	parked := linePartIssue("LEGION-73", "LEGION-73", "backlog", phase.Admitted, "LEGION-73")
	doneChild := planChild("LEGION-42", "LEGION-40", "LEGION-41", DoneStatus, phase.Done)
	issues := []Issue{
		// A root held before its retro for its children: one still in the workflow, one done.
		planHeld("LEGION-30", "LEGION-30", nil, phase.Retro, HoldForChildren),
		planChild("LEGION-31", "LEGION-30", "LEGION-30", "in_progress", phase.Implementing),
		planChild("LEGION-32", "LEGION-30", "LEGION-30", DoneStatus, phase.Done),
		// A child held before its retro for its own children: its child is done and out of the
		// live read, and that child's child is still at work; the issue beside it is not beneath it.
		linePartIssue("LEGION-40", "LEGION-40", "in_progress", phase.Implementing, "LEGION-40"),
		planHeld("LEGION-41", "LEGION-40", new("LEGION-40"), phase.Retro, HoldForChildren),
		planChild("LEGION-43", "LEGION-40", "LEGION-42", "in_progress", phase.Implementing),
		planChild("LEGION-44", "LEGION-40", "LEGION-40", "in_progress", phase.Implementing),
		// Tasks stopped, where a running task keeps no slot and where one keeps a slot.
		planStopped("LEGION-50", "LEGION-50", nil, phase.Accepting),
		planStopped("LEGION-51", "LEGION-51", nil, phase.Retro),
		planStopped("LEGION-52", "LEGION-52", nil, phase.Merging),
		planStopped("LEGION-60", "LEGION-60", nil, phase.Testing),
		// The controls.
		planHeld("LEGION-61", "LEGION-61", nil, phase.Retro, HoldEscalated),
		planHeld("LEGION-62", "LEGION-62", nil, phase.Retro, ""),
		planHeld("LEGION-63", "LEGION-63", nil, phase.Implementing, ""),
		// Earlier words: a Dispatch blocker, and a tree a person parked.
		planHeld("LEGION-70", "LEGION-70", nil, phase.Retro, HoldForChildren),
		planChild("LEGION-71", "LEGION-70", "LEGION-70", "in_progress", phase.Implementing),
		parked,
		planStopped("LEGION-72", "LEGION-73", new("LEGION-73"), phase.Merging),
		// Roots held before their retro with nothing beneath them in the workflow: one a root of
		// another tree rests on, one an open Dispatch child holds, and one held by both, which
		// names the resting root, the hold that comes first in R8's order.
		planHeld("LEGION-80", "LEGION-80", nil, phase.Retro, HoldForChildren),
		planHeld("LEGION-81", "LEGION-81", nil, phase.Retro, HoldForChildren),
		planHeld("LEGION-82", "LEGION-82", nil, phase.Retro, HoldForChildren),
	}
	facts := planHoldFacts([]string{"LEGION-30", "LEGION-40", "LEGION-50", "LEGION-51", "LEGION-52",
		"LEGION-60", "LEGION-61", "LEGION-62", "LEGION-63", "LEGION-70", "LEGION-73", "LEGION-80", "LEGION-81", "LEGION-82"}, doneChild)
	facts.Held = map[string][]string{"LEGION-70": {"LEGION-900"}}
	facts = withRetroHolds(facts, issues, map[string]ChildWait{
		"LEGION-81": {Parent: "LEGION-81", Open: []OpenChild{{Key: "LEGION-91", Status: "backlog"}}},
		"LEGION-82": {Parent: "LEGION-82", Open: []OpenChild{{Key: "LEGION-93", Status: "todo"}}},
	}, map[string][]RestingRoot{
		"LEGION-80": {{Key: "LEGION-90", Phase: phase.Implementing, Steps: []DesignStep{DesignStepSpec}}},
		"LEGION-82": {{Key: "LEGION-92", Phase: phase.Admitted, Steps: []DesignStep{DesignStepSpec}}},
	})
	held := heldFactsOf(issues, facts)
	byKey := held.ByKey

	for _, tc := range []struct {
		name   string
		issue  string
		word   HeldReason
		heldBy []string
	}{
		{"a root held before its retro names its child in the workflow", "LEGION-30", HeldChildrenBeforeRetro, []string{"LEGION-31"}},
		{"a child held before its retro names the issue beneath its done child", "LEGION-41", HeldChildrenBeforeRetro, []string{"LEGION-43"}},
		{"a task stopped in accepting", "LEGION-50", HeldTasksStopped, nil},
		{"a task stopped in its retro", "LEGION-51", HeldTasksStopped, nil},
		{"a task stopped in its merge", "LEGION-52", HeldTasksStopped, nil},
		{"a task stopped in testing, where a running task keeps a slot", "LEGION-60", HeldTasksStopped, nil},
		{"control: an escalated hold from retro", "LEGION-61", HeldUnclassified, nil},
		{"control: a failed claim from retro, the hold of an issue with no plan rows", "LEGION-62", HeldUnclassified, nil},
		{"control: a failed claim from implementing, the hold of an issue with no plan rows", "LEGION-63", HeldUnclassified, nil},
		{"a Dispatch blocker answers before the hold for children", "LEGION-70", HeldDispatchBlocker, []string{"LEGION-900"}},
		{"a parked tree answers before the stopped task", "LEGION-72", HeldTreeParked, []string{"LEGION-73"}},
		{"a root held before its retro names the root resting on it", "LEGION-80", HeldChildrenBeforeRetro, []string{"LEGION-90"}},
		{"a root held before its retro names its open Dispatch child", "LEGION-81", HeldChildrenBeforeRetro, []string{"LEGION-91"}},
		{"a resting root comes before an open Dispatch child", "LEGION-82", HeldChildrenBeforeRetro, []string{"LEGION-92"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			word, heldBy := HeldReasonOf(byKey[tc.issue], held)
			if word != tc.word || !reflect.DeepEqual(heldBy, tc.heldBy) {
				t.Fatalf("HeldReasonOf(%s) = %s %v, want %s %v", tc.issue, word, heldBy, tc.word, tc.heldBy)
			}
		})
	}

	// The chain is what names the grandchild: over the live records alone the walk up from
	// LEGION-43 stops at its done parent and reads only the root above, so LEGION-41 would name
	// nobody.
	alone := withRetroHolds(planHoldFacts([]string{"LEGION-40"}), issues, nil, nil)
	if word, heldBy := HeldReasonOf(byKey["LEGION-41"], heldFactsOf(issues, alone)); word != HeldChildrenBeforeRetro || heldBy != nil {
		t.Fatalf("HeldReasonOf(LEGION-41) with no record of LEGION-42 = %s %v, want children_before_retro naming nobody", word, heldBy)
	}
}

// The held list of a pass gives each state of a plan its word through the one assembly, with the
// issue at work beneath the held parent in the active set and the done one in no list, beside a
// failed claim's hold from retro, which reads unclassified as it does today.
func TestTheHeldListGivesEachHoldOfAPlanItsWord(t *testing.T) {
	admitted := time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)
	issues := []Issue{
		planHeld("LEGION-30", "LEGION-30", nil, phase.Retro, HoldForChildren),
		planChild("LEGION-31", "LEGION-30", "LEGION-30", "in_progress", phase.Implementing),
		planChild("LEGION-32", "LEGION-30", "LEGION-30", DoneStatus, phase.Done),
		planStopped("LEGION-52", "LEGION-52", nil, phase.Merging),
		planHeld("LEGION-62", "LEGION-62", nil, phase.Retro, ""),
	}
	facts := withRetroHolds(planHoldFacts([]string{"LEGION-30", "LEGION-52", "LEGION-62"}), issues, nil, nil)
	slots := []Slot{{Issue: "LEGION-31", Index: 0, AdmittedAt: admitted}}

	line, dropped := Waiting(issues, slots, facts)
	got := HeldList(issues, slots, line, dropped, facts)
	want := []HeldIssue{
		{Issue: "LEGION-30", Reason: HeldChildrenBeforeRetro, HeldBy: []string{"LEGION-31"}},
		{Issue: "LEGION-52", Reason: HeldTasksStopped},
		{Issue: "LEGION-62", Reason: HeldUnclassified},
	}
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
