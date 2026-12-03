package blockers

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// slotsAdmitted is the moment every slot of the slots reading's fixture was taken.
var slotsAdmitted = time.Date(2026, 11, 25, 6, 0, 0, 0, time.UTC)

// slotsIssue is one record of the slots reading's fixture under the project ACME, with the
// fields the waiting line reads and its own Dispatch priority: internal/admit's lineIssue
// (line_order_test.go) written for this package. A key that is not its tree's hangs directly under
// that tree's root.
func slotsIssue(key, tree, status string, stands phase.Phase, rank string, priority record.Priority) record.Issue {
	issue := record.Issue{Key: key, Tree: tree, Project: "ACME", Title: key, Phase: stands, Generation: 1,
		Status: status, DispatchStatus: status, Rank: rank, Priority: priority, HandedOver: true,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	if key != tree {
		issue.Parent = record.ParentOf(tree)
	}
	return issue
}

// slotsLine is one project's records as the slots reading reads them: the issues, the slots and
// the facts the line is built from.
type slotsLine struct {
	issues []record.Issue
	slots  []record.Slot
	facts  record.LineFacts
}

// add records issue, holding no slot.
func (f *slotsLine) add(issue record.Issue) {
	f.issues = append(f.issues, issue)
}

// hold records issue as a slot holder: its record, its slot, and its tree's lifecycle open under
// the workflow.
func (f *slotsLine) hold(issue record.Issue) {
	f.add(issue)
	f.slots = append(f.slots, record.Slot{Issue: issue.Key, Index: len(f.slots), AdmittedAt: slotsAdmitted})
	f.facts.Lifecycles[issue.Tree] = treelifecycle.Lifecycle{Tree: issue.Tree, Authority: treelifecycle.AuthorityWorkflow}
}

// SlotsReading counts a holder where the current decision lists the first issue that waits for a
// slot above it, and no holder whose decision names only a later waiter above it. With no current
// decision it names no first waiting issue and counts no holder, and its line says the count waits
// for Dispatch's decision.
func TestTheSlotsReadingUsesDispatchsHolderComparisons(t *testing.T) {
	twoWaiting := func(f *slotsLine) {
		f.add(slotsIssue("ACME-1", "ACME-1", "todo", phase.Admitted, "a", record.P2))
		f.add(slotsIssue("ACME-2", "ACME-2", "todo", phase.Admitted, "b", record.P2))
		f.hold(slotsIssue("ACME-3", "ACME-3", "in_progress", phase.Implementing, "c", record.P2))
		f.hold(slotsIssue("ACME-4", "ACME-4", "in_progress", phase.Implementing, "d", record.P2))
	}
	for _, tc := range []struct {
		name  string
		build func(f *slotsLine)
		// above is each holder's Above in the stored decision.
		above   map[string][]string
		current bool
		want    record.BelowFirstWaiting
		said    string
	}{
		{
			name: "a first waiting issue with no priority of its own under a P0 tree root",
			build: func(f *slotsLine) {
				// A running P0 tree ranked late, its root holding the row of its run and waiting on
				// its open child, so the root stands in no line, and that child, released with no
				// priority of its own and ranked after its root, waiting for its first phase.
				f.hold(slotsIssue("ACME-1", "ACME-1", "in_progress", phase.Admitted, "y", record.P0))
				f.add(slotsIssue("ACME-2", "ACME-1", "todo", phase.Admitted, "z", record.NoPriority))
				approved := 1
				f.facts.Gates["ACME-1"] = record.TreeGate{Rows: map[record.DesignStep]record.DesignGate{record.DesignStepSpec: {
					Issue: "ACME-1", Step: record.DesignStepSpec, LatestVersion: 1, ApprovedVersion: &approved,
					ApprovedMark: record.EventMark{Seq: 7, At: slotsAdmitted}, EverOpened: true}}}
				f.facts.ChildWaits["ACME-1"] = record.ChildWait{Parent: "ACME-1",
					Open: []record.OpenChild{{Key: "ACME-2", Status: "todo", Released: true}}}
				// A P3 root at work, ranked early.
				f.hold(slotsIssue("ACME-3", "ACME-3", "in_progress", phase.Implementing, "b", record.P3))
			},
			above:   map[string][]string{"ACME-1": {}, "ACME-3": {"ACME-2"}},
			current: true,
			want:    record.BelowFirstWaiting{Count: 1, First: "ACME-2"},
			said:    "1 holder ranks below ACME-2, which waits for a slot.",
		},
		{
			name:    "a holder the decision ranks below a waiting issue that is not the first",
			build:   twoWaiting,
			above:   map[string][]string{"ACME-3": {"ACME-1", "ACME-2"}, "ACME-4": {"ACME-2"}},
			current: true,
			want:    record.BelowFirstWaiting{Count: 1, First: "ACME-1"},
			said:    "1 holder ranks below ACME-1, which waits for a slot.",
		},
		{
			name:  "a stored decision that is not current",
			build: twoWaiting,
			above: map[string][]string{"ACME-3": {"ACME-1", "ACME-2"}, "ACME-4": {"ACME-2"}},
			said:  "The count of holders below the first waiting issue waits for Dispatch's delivery rank decision.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &slotsLine{facts: record.LineFacts{Rule: record.MainRule, Lifecycles: map[string]treelifecycle.Lifecycle{},
				Gates: map[string]record.TreeGate{}, Roots: map[string]record.Issue{}, ChildWaits: map[string]record.ChildWait{}}}
			tc.build(f)

			line, _ := record.Waiting(f.issues, f.slots, f.facts)
			d := &record.RankDecision{}
			for _, slot := range f.slots {
				d.Holders = append(d.Holders, record.RankHolder{Issue: slot.Issue, Above: tc.above[slot.Issue]})
			}
			f.facts.RankState.Decision, f.facts.RankCurrent = d, tc.current
			reading, _ := SlotsReading(SlotsInputs{Cap: 4, Issues: f.issues, Slots: f.slots, Facts: f.facts, Line: line})
			if reading.BelowFirstWaiting != tc.want {
				waiting := make([]string, len(line))
				for i, entry := range line {
					waiting[i] = entry.Issue.Key
				}
				t.Errorf("belowFirstWaiting = %+v, want %+v (the line %v, the decision's holders %+v)",
					reading.BelowFirstWaiting, tc.want, waiting, d.Holders)
			}
			if !strings.HasSuffix(reading.Line, ". "+tc.said) {
				t.Errorf("the slots line is %q, want it to end %q", reading.Line, tc.said)
			}
		})
	}
}
