package blockers

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

var slotsAdmitted = time.Date(2026, 11, 25, 6, 0, 0, 0, time.UTC)

func slotsIssue(key, status string, stands phase.Phase) record.Issue {
	return record.Issue{Key: key, Tree: key, Project: "ACME", Title: key, Phase: stands, Generation: 1,
		Status: status, DispatchStatus: status, HandedOver: true,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
}

type slotsLine struct {
	issues []record.Issue
	slots  []record.Slot
	facts  record.LineFacts
}

func (f *slotsLine) add(issue record.Issue) {
	f.issues = append(f.issues, issue)
}

func (f *slotsLine) hold(issue record.Issue) {
	f.add(issue)
	f.slots = append(f.slots, record.Slot{Issue: issue.Key, Index: len(f.slots), AdmittedAt: slotsAdmitted})
	f.facts.Lifecycles[issue.Tree] = treelifecycle.Lifecycle{Tree: issue.Tree, Authority: treelifecycle.AuthorityWorkflow}
}

func TestTheSlotsReadingCountsTheHoldersTheFirstWaitingIssueOutranksInDispatchsOrder(t *testing.T) {
	placed := func(place int) Row { return Row{Status: "todo", Known: true, Place: place, Placed: true} }
	unplaced := Row{Status: "todo", Known: true}
	for _, tc := range []struct {
		name    string
		rows    map[string]Row
		blocked []record.BlockedIssue
		want    *record.BelowFirstWaiting
		said    string
	}{
		{
			name: "placed above both holders",
			rows: map[string]Row{"ACME-1": placed(0), "ACME-3": placed(1), "ACME-4": placed(2)},
			want: &record.BelowFirstWaiting{Count: 2, First: "ACME-1"},
			said: "2 holders rank below ACME-1, which waits for a slot.",
		},
		{
			name: "placed between the holders",
			rows: map[string]Row{"ACME-3": placed(0), "ACME-1": placed(1), "ACME-4": placed(2)},
			want: &record.BelowFirstWaiting{Count: 1, First: "ACME-1"},
			said: "1 holder ranks below ACME-1, which waits for a slot.",
		},
		{
			name: "placed, over holders the order leaves out",
			rows: map[string]Row{"ACME-1": placed(4), "ACME-3": unplaced, "ACME-4": unplaced},
			want: &record.BelowFirstWaiting{Count: 2, First: "ACME-1"},
			said: "2 holders rank below ACME-1, which waits for a slot.",
		},
		{
			name: "left out of the order, under placed holders",
			rows: map[string]Row{"ACME-1": unplaced, "ACME-3": placed(0), "ACME-4": placed(1)},
			want: &record.BelowFirstWaiting{First: "ACME-1"},
			said: "0 holders rank below ACME-1, which waits for a slot.",
		},
		{
			name:    "no issue that waits for a slot alone",
			rows:    map[string]Row{"ACME-1": placed(0), "ACME-3": placed(1), "ACME-4": placed(2)},
			blocked: []record.BlockedIssue{{Issue: "ACME-1", BlockedBy: []string{"ACME-9"}}},
			want:    &record.BelowFirstWaiting{},
			said:    "No issue waits for a slot.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &slotsLine{facts: record.LineFacts{Rule: record.MainRule, Lifecycles: map[string]treelifecycle.Lifecycle{},
				Gates: map[string]record.TreeGate{}, Roots: map[string]record.Issue{}, ChildWaits: map[string]record.ChildWait{}}}
			f.add(slotsIssue("ACME-1", "todo", phase.Admitted))
			f.hold(slotsIssue("ACME-3", "in_progress", phase.Implementing))
			f.hold(slotsIssue("ACME-4", "in_progress", phase.Implementing))

			line, _ := record.Waiting(f.issues, f.slots, f.facts)
			reading, _ := SlotsReading(SlotsInputs{Cap: 4, Issues: f.issues, Slots: f.slots, Rows: tc.rows, Facts: f.facts, Line: line,
				Blocked: tc.blocked})
			if !reflect.DeepEqual(reading.BelowFirstWaiting, tc.want) {
				t.Errorf("belowFirstWaiting = %+v, want %+v (the order's places %+v)", reading.BelowFirstWaiting, tc.want, tc.rows)
			}
			if !strings.HasSuffix(reading.Line, ". "+tc.said) {
				t.Errorf("the slots line is %q, want it to end %q", reading.Line, tc.said)
			}
		})
	}
}

func TestSlotWaitersIsTheLinesMembersThatWaitForASlotAlone(t *testing.T) {
	entry := func(key string) record.LineEntry {
		return record.LineEntry{Issue: record.Issue{Key: key}, Kind: record.LineWaitingOnIssue}
	}
	holding, heldBack := entry("ACME-5"), entry("ACME-2")
	holding.Holds, heldBack.Waits = true, []string{"ACME-9"}
	line := []record.LineEntry{entry("ACME-6"), holding, heldBack, entry("ACME-1")}
	got := SlotWaiters(line, Blocked(nil, nil, line, record.LineFacts{}))
	if want := []string{"ACME-1", "ACME-6"}; !slices.Equal(got, want) {
		t.Fatalf("SlotWaiters = %v, want %v", got, want)
	}
	if got := SlotWaiters(nil, nil); len(got) != 0 {
		t.Fatalf("SlotWaiters of no line = %v, want none", got)
	}
}
