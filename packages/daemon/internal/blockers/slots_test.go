package blockers

import (
	"cmp"
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// slotsAdmitted is the moment every slot of the slots reading's fixture was taken.
var slotsAdmitted = time.Date(2026, 11, 25, 6, 0, 0, 0, time.UTC)

// slotsIssue is one record of the slots reading's fixture under the project ACME, with the
// fields the waiting line reads and its own Dispatch priority: internal/admit's lineIssue
// (line_order_test.go). The copied parent link is the only source of ancestry.
func slotsIssue(key, parent, status string, stands phase.Phase, rank string, priority record.Priority) record.Issue {
	issue := record.Issue{Key: key, Tree: key, Project: "ACME", Title: key, Phase: stands, Generation: 1,
		Status: status, DispatchStatus: status, Rank: rank, Priority: priority, HandedOver: true,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	if key != parent {
		issue.Parent = record.ParentOf(parent)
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

// hold records issue and its admission slot.
func (f *slotsLine) hold(issue record.Issue) {
	f.add(issue)
	f.slots = append(f.slots, record.Slot{Issue: issue.Key, Index: len(f.slots), AdmittedAt: slotsAdmitted})
}

// slotsChainRows supplies the copy's rows without a database; the placement test runs even
// without a test Postgres. Only ReadChains' three reads are used.
type slotsChainRows struct {
	record.Store
	issues []record.Issue
	rows   []record.ChainRow
}

func (s slotsChainRows) ChainRows(context.Context, pgx.Tx, string, []string) ([]record.ChainRow, error) {
	return s.rows, nil
}

func (s slotsChainRows) DispatchChildren(context.Context, pgx.Tx, string, []string) (map[string][]record.DispatchIssueRow, error) {
	return nil, nil
}

func (s slotsChainRows) IssuesByKey(context.Context, pgx.Tx, []string) ([]record.Issue, error) {
	return s.issues, nil
}

func (f *slotsLine) readChains(t *testing.T) {
	t.Helper()
	source := slotsChainRows{issues: f.issues}
	for _, issue := range f.issues {
		row := record.ChainRow{Key: issue.Key, Status: issue.Status, Present: true}
		if issue.Parent != nil {
			row.Parent = *issue.Parent
		}
		source.rows = append(source.rows, row)
	}
	var err error
	f.facts.Chains, err = record.ReadChains(t.Context(), nil, source, "ACME", nil)
	if err != nil {
		t.Fatal(err)
	}
}

// The slots reading counts the holders below the first issue that waits for a slot in the line's
// own order: by the band of the priority that places each first, and within one band by
// its tree root's rank and then its own. The line is the one record.Waiting builds over the
// records, and the reading is SlotsReading, the one the state and the tick both read.
//
// The chain supplies the fallback priority and rank of the highest issue in Legion's work.
func TestTheSlotsReadingPlacesEachHolderByThePriorityThatPlacesIt(t *testing.T) {
	t.Parallel()
	said := func(line []record.LineEntry) []string {
		keys := make([]string, len(line))
		for i, entry := range line {
			keys[i] = entry.Issue.Key + " at " + cmp.Or(entry.Priority.String(), "no priority")
		}
		return keys
	}
	for _, tc := range []struct {
		name  string
		build func(f *slotsLine)
		first string
		want  int
	}{
		{
			name: "a P0 first waiting issue ranked late and a P3 holder ranked early",
			build: func(f *slotsLine) {
				f.add(slotsIssue("ACME-1", "ACME-1", "todo", phase.Admitted, "y", record.P0))
				f.hold(slotsIssue("ACME-2", "ACME-2", "in_progress", phase.Implementing, "b", record.P3))
			},
			first: "ACME-1", want: 1,
		},
		{
			name: "a P3 first waiting issue ranked early and a P0 holder ranked late",
			build: func(f *slotsLine) {
				f.add(slotsIssue("ACME-1", "ACME-1", "todo", phase.Admitted, "b", record.P3))
				f.hold(slotsIssue("ACME-2", "ACME-2", "in_progress", phase.Implementing, "y", record.P0))
			},
			first: "ACME-1", want: 0,
		},
		{
			name: "a holder with no priority of its own under a P0 tree root the records hold",
			build: func(f *slotsLine) {
				f.add(slotsIssue("ACME-1", "ACME-1", "todo", phase.Admitted, "b", record.P3))
				f.hold(slotsIssue("ACME-2", "ACME-2", "in_progress", phase.Implementing, "y", record.P0))
				f.hold(slotsIssue("ACME-3", "ACME-2", "in_progress", phase.Implementing, "c", record.NoPriority))
			},
			first: "ACME-1", want: 0,
		},
		{
			name: "a done ancestor is no longer the holder's top issue",
			build: func(f *slotsLine) {
				f.add(slotsIssue("ACME-1", "ACME-1", "todo", phase.Admitted, "b", record.P3))
				f.add(slotsIssue("ACME-2", "ACME-2", "done", phase.Done, "y", record.P0))
				f.hold(slotsIssue("ACME-3", "ACME-2", "in_progress", phase.Implementing, "c", record.NoPriority))
			},
			first: "ACME-1", want: 1,
		},
		{
			name: "a holder with no priority on itself or its tree root ranked early",
			build: func(f *slotsLine) {
				f.add(slotsIssue("ACME-1", "ACME-1", "todo", phase.Admitted, "y", record.P3))
				f.hold(slotsIssue("ACME-2", "ACME-2", "in_progress", phase.Implementing, "b", record.NoPriority))
			},
			first: "ACME-1", want: 1,
		},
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
			first: "ACME-2", want: 1,
		},
		{
			name: "one band on both sides, which falls to rank",
			build: func(f *slotsLine) {
				f.add(slotsIssue("ACME-1", "ACME-1", "todo", phase.Admitted, "m", record.P1))
				f.hold(slotsIssue("ACME-2", "ACME-2", "in_progress", phase.Implementing, "b", record.P1))
				f.hold(slotsIssue("ACME-3", "ACME-3", "in_progress", phase.Implementing, "y", record.P1))
			},
			first: "ACME-1", want: 1,
		},
		{
			name: "a shared stored tree disagrees with the order of two Dispatch top issues",
			build: func(f *slotsLine) {
				waiter := slotsIssue("ACME-1", "ACME-1", "todo", phase.Admitted, "m", record.P1)
				holder := slotsIssue("ACME-3", "ACME-2", "in_progress", phase.Implementing, "a", record.P1)
				// The holder's own rank sorts before the waiter; its Dispatch parent sorts after.
				holder.Tree = waiter.Key
				f.add(waiter)
				f.add(slotsIssue("ACME-2", "ACME-2", "in_progress", phase.Implementing, "z", record.P1))
				f.hold(holder)
			},
			first: "ACME-1", want: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &slotsLine{facts: record.LineFacts{Rule: record.MainRule,
				Gates: map[string]record.TreeGate{}, ChildWaits: map[string]record.ChildWait{}}}
			tc.build(f)
			f.readChains(t)

			line, _ := record.Waiting(f.issues, f.slots, f.facts)
			reading, _ := SlotsReading(SlotsInputs{Cap: 4, Issues: f.issues, Slots: f.slots, Facts: f.facts, Line: line})
			if want := (record.BelowFirstWaiting{Count: tc.want, First: tc.first}); reading.BelowFirstWaiting != want {
				t.Errorf("belowFirstWaiting = %+v, want %+v (the line %v, the slots %v)",
					reading.BelowFirstWaiting, want, said(line), f.slots)
			}
		})
	}
}
