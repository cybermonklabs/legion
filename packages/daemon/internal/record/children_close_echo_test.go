package record

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestACommittedChildCloseCountsBeforeItsDispatchEcho(t *testing.T) {
	t.Parallel()
	const parent, child = "LEGION-720", "LEGION-721"
	for _, tree := range []string{parent, child} {
		for _, tc := range []struct {
			name   string
			status string
			seq    int64
		}{
			{name: "older todo before the close echo", status: "todo", seq: 39},
			{name: "same-sequence todo before the close echo", status: "todo", seq: 40},
			{name: "same-sequence testing before the close echo", status: "testing", seq: 40},
			{name: "mirrored done before the record applies the close echo", status: "done", seq: 41},
			{name: "newer testing before the close echo", status: "testing", seq: 42},
			{name: "newer backlog before the close echo", status: "backlog", seq: 42},
			{name: "newer unknown status before the close echo", status: "future_status", seq: 42},
			{name: "newer icebox before the close echo", status: "icebox", seq: 42},
		} {
			t.Run(tree+"/"+tc.name, func(t *testing.T) {
				recorded := Issue{Key: child, Tree: tree, Parent: ParentOf(parent), Phase: phase.Done,
					Status: DoneStatus, DispatchStatus: "testing", LastDispatchSeq: 40}
				row := DispatchIssueRow{Key: child, Parent: parent, Status: tc.status, Seq: tc.seq}
				if ChildOpen(row, &recorded) {
					t.Errorf("ChildOpen(%+v, %+v) = true, want false before the record applies Dispatch's close", row, recorded)
				}
				pass := &passChain{issues: []Issue{{Key: parent, Tree: parent, Phase: phase.Implementing, Status: "in_progress"}}}
				waits := childWaits(pass, map[string][]DispatchIssueRow{parent: {row}}, map[string]Issue{child: recorded}, nil)
				if _, held := waits[parent]; held {
					t.Errorf("childWaits = %+v, want %s held on no child", waits, parent)
				}
			})
		}
	}
}

func TestANewerTodoOfAClosedMemberHoldsItsParentUntilItsRecordTakesIt(t *testing.T) {
	t.Parallel()
	const parent, child = "LEGION-770", "LEGION-771"
	for _, tc := range []struct {
		name, tree, applied string
		seq                 int64
		open                bool
	}{
		{name: "member, newer todo before the close echo", tree: parent, applied: "testing", seq: 42, open: true},
		{name: "member, newer todo after the close echo", tree: parent, applied: DoneStatus, seq: 42, open: true},
		{name: "member, newer todo over the todo its record applied", tree: parent, applied: "todo", seq: 42, open: true},
		{name: "member, todo at the record's sequence", tree: parent, applied: "todo", seq: 40},
		{name: "member, older todo", tree: parent, applied: "testing", seq: 39},
		{name: "own root, newer todo before the close echo", tree: child, applied: "testing", seq: 42},
		{name: "own root, newer todo over the todo its record applied", tree: child, applied: "todo", seq: 42},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorded := Issue{Key: child, Tree: tc.tree, Parent: ParentOf(parent), Phase: phase.Done,
				Status: DoneStatus, DispatchStatus: tc.applied, LastDispatchSeq: 40}
			row := DispatchIssueRow{Key: child, Parent: parent, Status: "todo", Seq: tc.seq}
			if got := ChildOpen(row, &recorded); got != tc.open {
				t.Errorf("ChildOpen(%+v, %+v) = %t, want %t", row, recorded, got, tc.open)
			}
			pass := &passChain{issues: []Issue{{Key: parent, Tree: parent, Phase: phase.Implementing, Status: "in_progress"}}}
			waits := childWaits(pass, map[string][]DispatchIssueRow{parent: {row}}, map[string]Issue{child: recorded}, nil)
			if _, held := waits[parent]; held != tc.open {
				t.Errorf("childWaits = %+v, want %s held %t", waits, parent, tc.open)
			}
		})
	}
}

func TestANewerMirrorReopenAfterTheCloseEchoHoldsItsParent(t *testing.T) {
	t.Parallel()
	const parent, child = "LEGION-750", "LEGION-751"
	for _, tc := range []struct {
		name   string
		status string
		seq    int64
		open   bool
	}{
		{name: "newer todo", status: "todo", seq: 42, open: true},
		{name: "newer in_progress", status: "in_progress", seq: 42, open: true},
		{name: "newer testing", status: "testing", seq: 42, open: true},
		{name: "newer needs_review", status: "needs_review", seq: 42, open: true},
		{name: "newer retro", status: "retro", seq: 42, open: true},
		{name: "newer unknown status", status: "future_status", seq: 42, open: true},
		{name: "todo at the close echo's sequence", status: "todo", seq: 41},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorded := Issue{Key: child, Tree: parent, Parent: ParentOf(parent), Phase: phase.Done,
				Status: DoneStatus, DispatchStatus: DoneStatus, LastDispatchSeq: 41}
			row := DispatchIssueRow{Key: child, Parent: parent, Status: tc.status, Seq: tc.seq}
			if got := ChildOpen(row, &recorded); got != tc.open {
				t.Errorf("ChildOpen(%+v, %+v) = %t, want %t after the close echo", row, recorded, got, tc.open)
			}
		})
	}
}

func TestAnUnsequencedChildReadKeepsTheStatusAndTreeRules(t *testing.T) {
	t.Parallel()
	const parent, child = "LEGION-760", "LEGION-761"
	for _, tc := range []struct {
		name, tree, handedOver string
		statusRules            bool
	}{
		{name: "member", tree: parent, statusRules: true},
		{name: "root", tree: child},
		{name: "handed over", tree: parent, handedOver: parent},
	} {
		for _, status := range []string{"todo", "in_progress", "testing", "future_status", "backlog", "triage", "done", "icebox"} {
			t.Run(tc.name+"/"+status, func(t *testing.T) {
				recorded := Issue{Key: child, Tree: tc.tree, Parent: ParentOf(parent), Phase: phase.Done,
					Status: DoneStatus, DispatchStatus: DoneStatus, LastDispatchSeq: 41, HandedOverFrom: tc.handedOver}
				row := DispatchIssueRow{Key: child, Parent: parent, Status: status}
				want := tc.statusRules && status != "backlog" && status != "triage" && status != "done" && status != "icebox"
				if got := ChildOpen(row, &recorded); got != want {
					t.Fatalf("ChildOpen(%+v, %+v) = %t, want %t without a sequence", row, recorded, got, want)
				}
			})
		}
	}
}

func TestAReopenedChildHoldsItsParentAfterTheRecordAppliesIt(t *testing.T) {
	t.Parallel()
	const parent, child = "LEGION-730", "LEGION-731"
	for _, tree := range []string{parent, child} {
		t.Run(tree, func(t *testing.T) {
			recorded := Issue{Key: child, Tree: tree, Parent: ParentOf(parent), Phase: phase.Admitted,
				Status: "todo", DispatchStatus: "todo", LastDispatchSeq: 42}
			row := DispatchIssueRow{Key: child, Parent: parent, Status: "todo", Seq: 42}
			if !ChildOpen(row, &recorded) {
				t.Fatalf("ChildOpen(%+v, %+v) = false, want the applied reopen to hold its parent", row, recorded)
			}
		})
	}
}

func TestAnUnrecordedChildStillHoldsItsParentBeforeRelease(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "triage", "todo", "testing", "future_status", "done", "icebox"} {
		t.Run(status, func(t *testing.T) {
			row := DispatchIssueRow{Key: "LEGION-741", Status: status, Seq: 42}
			want := status != "done" && status != "icebox"
			if got := ChildOpen(row, nil); got != want {
				t.Fatalf("ChildOpen(%+v, nil) = %t, want %t", row, got, want)
			}
		})
	}
}

// A checks close no longer commits done: the daemon asks Dispatch to close the child and leaves
// its status at the phase it ended in until Dispatch's close arrives. A child that ended there has
// finished, so it holds its parent no longer; one that has not, still does.
func TestAChildClosedOnItsChecksHoldsItsParentNoLongerBeforeDispatchsClose(t *testing.T) {
	t.Parallel()
	const parent, child = "LEGION-780", "LEGION-781"
	closedAt := time.Date(2026, 12, 25, 19, 59, 43, 0, time.UTC)
	for _, tc := range []struct {
		name, phaseName, status, dispatch string
		closedOnChecks                    bool
		row                               string
		seq                               int64
		open                              bool
	}{
		{name: "closed on its checks, its testing kept", phaseName: "done", status: "testing", dispatch: "testing",
			closedOnChecks: true, row: "testing", seq: 40},
		{name: "closed on its checks, Dispatch newer at testing", phaseName: "done", status: "testing", dispatch: "testing",
			closedOnChecks: true, row: "testing", seq: 42},
		{name: "closed on its checks, its retro kept", phaseName: "done", status: "retro", dispatch: "retro",
			closedOnChecks: true, row: "retro", seq: 42},
		{name: "done with no close of its own, a person's todo", phaseName: "done", status: "testing", dispatch: "testing",
			row: "todo", seq: 42, open: true},
		{name: "done with no close of its own, still testing", phaseName: "done", status: "testing", dispatch: "testing",
			row: "testing", seq: 42, open: true},
		{name: "verifying, its checks still to come", phaseName: "verifying", status: "testing", dispatch: "testing",
			row: "testing", seq: 42},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorded := Issue{Key: child, Tree: parent, Parent: ParentOf(parent), Phase: phase.Phase(tc.phaseName),
				Status: tc.status, DispatchStatus: tc.dispatch, LastDispatchSeq: 40}
			if tc.closedOnChecks {
				recorded.ClosedOnChecksAt = &closedAt
			}
			row := DispatchIssueRow{Key: child, Parent: parent, Status: tc.row, Seq: tc.seq}
			if got := ChildOpen(row, &recorded); got != tc.open {
				t.Errorf("ChildOpen(%+v, %+v) = %t, want %t", row, recorded, got, tc.open)
			}
			pass := &passChain{issues: []Issue{{Key: parent, Tree: parent, Phase: phase.Implementing, Status: "in_progress"}}}
			waits := childWaits(pass, map[string][]DispatchIssueRow{parent: {row}}, map[string]Issue{child: recorded}, nil)
			if _, held := waits[parent]; held != tc.open {
				t.Errorf("childWaits = %+v, want %s held %t", waits, parent, tc.open)
			}
		})
	}
}
