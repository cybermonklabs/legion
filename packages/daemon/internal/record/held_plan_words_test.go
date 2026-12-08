package record

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// slotlessPastReview is the daemon's own rule with no slot kept in accepting, retro or merging:
// a rule under which a run past its review works, or stops, holding no row. The words that speak
// of an issue keeping no slot where it stands (task_stopped and at_work) read it under such a
// rule, while the daemon's own keeps a row in each of those phases.
func slotlessPastReview() SlotRule {
	return ruleWith("main with no slot past the review", func(rule *SlotRule) {
		rule.KeepsSlotIn = slices.DeleteFunc(rule.KeepsSlotIn, PastReviewSlotPhase)
	})
}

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

// planChild is the record of key beneath parent in tree, standing in stands at status.
func planChild(key, tree, parent, status string, stands phase.Phase) Issue {
	issue := linePartIssue(key, tree, status, stands, key)
	issue.Parent = &parent
	return issue
}

// The two holds an owner's plan makes each read a word of their own in the held list, in place
// of unclassified, which C2 calls a gap in the words (HeldUnclassified). A parent held before
// its retro for the issues beneath it (HoldForChildren) reads children_before_retro and names
// each of them whose work has still to happen (WorkBeneath, over the chain the pass walks, so a
// grandchild under a child already done is named and an issue beside the parent is not). A task
// its owner stopped (HoldTaskStopped) reads task_stopped where it keeps no slot where it stands
// under the facts' rule, and names nobody: under a rule that keeps none past the review, a task
// stopped in accepting, retro or merging.
//
// The controls read unclassified, as each reads it today: a hold of any other reason — a failed
// claim, which is the only hold an issue with no plan rows has, and an escalation — and a
// stopped task that keeps its slot but has no slot row, since such an issue should stand in the
// active set and its absence from it is the gap unclassified reports. Under the daemon's own rule
// a task stopped in accepting, retro or merging is such a control: that rule keeps its row there.
// A word above the two new ones that is true of the issue still answers first.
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
		// Tasks stopped where they keep no slot.
		planHeld("LEGION-50", "LEGION-50", nil, phase.Accepting, HoldTaskStopped),
		planHeld("LEGION-51", "LEGION-51", nil, phase.Retro, HoldTaskStopped),
		planHeld("LEGION-52", "LEGION-52", nil, phase.Merging, HoldTaskStopped),
		// The controls.
		planHeld("LEGION-60", "LEGION-60", nil, phase.Testing, HoldTaskStopped),
		planHeld("LEGION-61", "LEGION-61", nil, phase.Retro, HoldEscalated),
		planHeld("LEGION-62", "LEGION-62", nil, phase.Retro, ""),
		planHeld("LEGION-63", "LEGION-63", nil, phase.Implementing, ""),
		// Earlier words: a Dispatch blocker, and a tree a person parked.
		planHeld("LEGION-70", "LEGION-70", nil, phase.Retro, HoldForChildren),
		planChild("LEGION-71", "LEGION-70", "LEGION-70", "in_progress", phase.Implementing),
		parked,
		planHeld("LEGION-72", "LEGION-73", new("LEGION-73"), phase.Merging, HoldTaskStopped),
		// Roots held before their retro with nothing beneath them in the workflow: one a root of
		// another tree rests on, one an open Dispatch child holds, and one held by both, which
		// names the resting root, the hold that comes first in R8's order.
		planHeld("LEGION-80", "LEGION-80", nil, phase.Retro, HoldForChildren),
		planHeld("LEGION-81", "LEGION-81", nil, phase.Retro, HoldForChildren),
		planHeld("LEGION-82", "LEGION-82", nil, phase.Retro, HoldForChildren),
	}
	for _, rule := range []struct {
		rule SlotRule
		// pastReview is the word of a task stopped in accepting, retro or merging under rule.
		pastReview HeldReason
	}{
		{MainRule, HeldUnclassified},
		{slotlessPastReview(), HeldTaskStopped},
	} {
		t.Run(rule.rule.Name, func(t *testing.T) {
			facts := planHoldFacts([]string{"LEGION-30", "LEGION-40", "LEGION-50", "LEGION-51", "LEGION-52",
				"LEGION-60", "LEGION-61", "LEGION-62", "LEGION-63", "LEGION-70", "LEGION-73", "LEGION-80", "LEGION-81", "LEGION-82"}, doneChild)
			facts.Rule = rule.rule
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
				{"a task stopped in accepting", "LEGION-50", rule.pastReview, nil},
				{"a task stopped in its retro", "LEGION-51", rule.pastReview, nil},
				{"a task stopped in its merge", "LEGION-52", rule.pastReview, nil},
				{"control: a stopped task that keeps its slot and holds none", "LEGION-60", HeldUnclassified, nil},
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
		})
	}

	// The chain is what names the grandchild: over the live records alone the walk up from
	// LEGION-43 stops at its done parent and reads only the root above, so LEGION-41 would name
	// nobody.
	alone := heldFactsOf(issues, withRetroHolds(planHoldFacts([]string{"LEGION-40"}), issues, nil, nil))
	if word, heldBy := HeldReasonOf(alone.ByKey["LEGION-41"], alone); word != HeldChildrenBeforeRetro || heldBy != nil {
		t.Fatalf("HeldReasonOf(LEGION-41) with no record of LEGION-42 = %s %v, want children_before_retro naming nobody", word, heldBy)
	}
}

// The held list of a pass gives each hold of a plan its word through the one assembly, with the
// issue at work beneath the held parent in the active set and the done one in no list, beside a
// failed claim's hold from retro, which reads unclassified as it does today. The task stopped in
// its merge reads task_stopped under a rule that keeps no slot there, and unclassified under the
// daemon's own, which keeps its row there and finds none.
func TestTheHeldListGivesEachHoldOfAPlanItsWord(t *testing.T) {
	admitted := time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)
	issues := []Issue{
		planHeld("LEGION-30", "LEGION-30", nil, phase.Retro, HoldForChildren),
		planChild("LEGION-31", "LEGION-30", "LEGION-30", "in_progress", phase.Implementing),
		planChild("LEGION-32", "LEGION-30", "LEGION-30", DoneStatus, phase.Done),
		planHeld("LEGION-52", "LEGION-52", nil, phase.Merging, HoldTaskStopped),
		planHeld("LEGION-62", "LEGION-62", nil, phase.Retro, ""),
	}
	slots := []Slot{{Issue: "LEGION-31", Index: 0, AdmittedAt: admitted}}
	for _, rule := range []struct {
		rule    SlotRule
		stopped HeldReason
	}{
		{MainRule, HeldUnclassified},
		{slotlessPastReview(), HeldTaskStopped},
	} {
		facts := planHoldFacts([]string{"LEGION-30", "LEGION-52", "LEGION-62"})
		facts.Rule = rule.rule
		facts = withRetroHolds(facts, issues, nil, nil)

		line, dropped := Waiting(issues, slots, facts)
		got := HeldList(issues, slots, line, dropped, facts)
		want := []HeldIssue{
			{Issue: "LEGION-30", Reason: HeldChildrenBeforeRetro, HeldBy: []string{"LEGION-31"}},
			{Issue: "LEGION-52", Reason: rule.stopped},
			{Issue: "LEGION-62", Reason: HeldUnclassified},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("under %q the held list = %+v, want %+v", rule.rule.Name, got, want)
		}
	}
}

// A merged issue whose close waits stands in verifying, a phase no role works that keeps no slot
// under any rule, so the ladder reads its own word for it (close_waits) and names nobody, not
// at_work, whose sentence that the issue's workers run is false of it. The control is an issue in
// merging under a rule that keeps no slot there: it is not held either and so reads at_work. Under
// the daemon's own rule the same merging issue keeps its slot, and with no row reads the gap
// unclassified reports, never at_work. All stand in trees whose gates are open and whose
// lifecycles the workflow holds, so no word above answers first.
func TestAnIssueInVerifyingReadsCloseWaitsNotAtWork(t *testing.T) {
	verifying := linePartIssue("LEGION-85", "LEGION-85", "testing", phase.Verifying, "LEGION-85")
	merging := linePartIssue("LEGION-86", "LEGION-86", "needs_review", phase.Merging, "LEGION-86")
	issues := []Issue{verifying, merging}
	for _, rule := range []struct {
		rule    SlotRule
		merging HeldReason
	}{
		{MainRule, HeldUnclassified},
		{slotlessPastReview(), HeldAtWork},
	} {
		facts := planHoldFacts([]string{"LEGION-85", "LEGION-86"})
		facts.Rule = rule.rule
		held := heldFactsOf(issues, facts)

		if word, heldBy := HeldReasonOf(held.ByKey["LEGION-85"], held); word != HeldCloseWaits || heldBy != nil {
			t.Fatalf("under %q HeldReasonOf(a verifying issue) = %s %v, want close_waits naming nobody", rule.rule.Name, word, heldBy)
		}
		if word, _ := HeldReasonOf(held.ByKey["LEGION-86"], held); word != rule.merging {
			t.Fatalf("under %q HeldReasonOf(a merging issue) = %s, want %s", rule.rule.Name, word, rule.merging)
		}
	}
}
