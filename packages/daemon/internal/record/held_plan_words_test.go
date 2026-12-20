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

// planHeld is the record of key held from from for reason, as the workflow writes a hold: at
// the status of the last step it ran, since a hold writes no Dispatch status of its own.
func planHeld(key, tree string, parent *string, from phase.Phase, reason HoldReason) Issue {
	issue := linePartIssue(key, tree, "needs_review", phase.Held, key)
	issue.Parent = parent
	issue.Hold = &Hold{From: from, Reason: reason}
	return issue
}

// The hold an owner's plan makes reads a word of its own in the held list, in place of
// unclassified, which C2 calls a gap in the words (HeldUnclassified). A task its owner stopped
// (HoldTaskStopped) reads task_stopped where it keeps no slot where it stands, and names nobody.
//
// The controls read unclassified, as each reads it today: a hold of any other reason — a failed
// claim, which is the only hold an issue with no plan rows has, and an escalation — and a
// stopped task that keeps its slot but has no slot row, since such an issue should stand in the
// active set and its absence from it is the gap unclassified reports. A word above task_stopped
// that is true of the issue still answers first.
func TestEachHoldOfAPlanReadsItsOwnHeldWord(t *testing.T) {
	parked := linePartIssue("LEGION-73", "LEGION-73", "backlog", phase.Admitted, "LEGION-73")
	issues := []Issue{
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
		planHeld("LEGION-70", "LEGION-70", nil, phase.Merging, HoldTaskStopped),
		parked,
		planHeld("LEGION-72", "LEGION-73", new("LEGION-73"), phase.Merging, HoldTaskStopped),
	}
	facts := planHoldFacts([]string{"LEGION-50", "LEGION-51", "LEGION-52",
		"LEGION-60", "LEGION-61", "LEGION-62", "LEGION-63", "LEGION-70", "LEGION-73"})
	facts.Held = map[string][]string{"LEGION-70": {"LEGION-900"}}
	held := heldFactsOf(issues, facts)
	byKey := held.ByKey

	for _, tc := range []struct {
		name   string
		issue  string
		word   HeldReason
		heldBy []string
	}{
		{"a task stopped in accepting", "LEGION-50", HeldTaskStopped, nil},
		{"a task stopped in its retro", "LEGION-51", HeldTaskStopped, nil},
		{"a task stopped in its merge", "LEGION-52", HeldTaskStopped, nil},
		{"control: a stopped task that keeps its slot and holds none", "LEGION-60", HeldUnclassified, nil},
		{"control: an escalated hold from retro", "LEGION-61", HeldUnclassified, nil},
		{"control: a failed claim from retro, the hold of an issue with no plan rows", "LEGION-62", HeldUnclassified, nil},
		{"control: a failed claim from implementing, the hold of an issue with no plan rows", "LEGION-63", HeldUnclassified, nil},
		{"a Dispatch blocker answers before the stopped task", "LEGION-70", HeldDispatchBlocker, []string{"LEGION-900"}},
		{"a parked tree answers before the stopped task", "LEGION-72", HeldTreeParked, []string{"LEGION-73"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			word, heldBy := HeldReasonOf(byKey[tc.issue], held)
			if word != tc.word || !reflect.DeepEqual(heldBy, tc.heldBy) {
				t.Fatalf("HeldReasonOf(%s) = %s %v, want %s %v", tc.issue, word, heldBy, tc.word, tc.heldBy)
			}
		})
	}
}

// The held list of a pass gives the hold of a plan its word through the one assembly, beside a
// failed claim's hold from retro, which reads unclassified as it does today.
func TestTheHeldListGivesEachHoldOfAPlanItsWord(t *testing.T) {
	issues := []Issue{
		planHeld("LEGION-52", "LEGION-52", nil, phase.Merging, HoldTaskStopped),
		planHeld("LEGION-62", "LEGION-62", nil, phase.Retro, ""),
	}
	facts := planHoldFacts([]string{"LEGION-52", "LEGION-62"})

	line, dropped := Waiting(issues, nil, facts)
	got := HeldList(issues, nil, line, dropped, facts)
	want := []HeldIssue{
		{Issue: "LEGION-52", Reason: HeldTaskStopped},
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
