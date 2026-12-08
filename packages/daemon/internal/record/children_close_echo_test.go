package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The close is committed before its Dispatch echo. In the sequenced mirror, only a different
// open status strictly past the record's applied sequence can supersede it.
func TestACommittedChildCloseCountsBeforeItsDispatchEcho(t *testing.T) {
	const parent, child = "LEGION-720", "LEGION-721"
	for _, tree := range []string{parent, child} {
		for _, tc := range []struct {
			name   string
			status string
			seq    int64
			open   bool
		}{
			{name: "older mirror", status: "todo", seq: 39},
			{name: "same sequence different status", status: "todo", seq: 40},
			{name: "same sequence before echo", status: "testing", seq: 40},
			{name: "close echo", status: "done", seq: 41},
			{name: "newer mirror reopen before record", status: "todo", seq: 42, open: true},
			{name: "newer message before close echo", status: "testing", seq: 42},
			{name: "newer mirror backlog before record", status: "backlog", seq: 42, open: true},
			{name: "newer unknown status before record", status: "future_status", seq: 42, open: true},
			{name: "newer icebox", status: "icebox", seq: 42},
		} {
			t.Run(tree+"/"+tc.name, func(t *testing.T) {
				recorded := Issue{Key: child, Tree: tree, Parent: ParentOf(parent), Phase: phase.Done,
					Status: DoneStatus, DispatchStatus: "testing", LastDispatchSeq: 40}
				row := DispatchIssueRow{Key: child, Parent: parent, Status: tc.status, Seq: tc.seq}
				if got := ChildOpen(row, &recorded); got != tc.open {
					t.Errorf("ChildOpen(%+v, %+v) = %t, want %t", row, recorded, got, tc.open)
				}
				pass := &passChain{issues: []Issue{{Key: parent, Tree: parent, Phase: phase.Implementing, Status: "in_progress"}}}
				waits := childWaits(pass, map[string][]DispatchIssueRow{parent: {row}}, map[string]Issue{child: recorded})
				if wait, held := waits[parent]; held != tc.open || held && (len(wait.Open) != 1 || wait.Open[0].Key != child) {
					t.Errorf("childWaits = %+v, want held %t on %s", waits, tc.open, child)
				}
			})
		}
	}
}

func TestANewerMirrorReopenAfterTheCloseEchoHoldsItsParent(t *testing.T) {
	recorded := Issue{Key: "LEGION-751", Tree: "LEGION-750", Phase: phase.Done,
		Status: DoneStatus, DispatchStatus: DoneStatus, LastDispatchSeq: 41}
	for _, status := range []string{"todo", "testing", "backlog", "triage", "future_status"} {
		t.Run(status, func(t *testing.T) {
			row := DispatchIssueRow{Key: recorded.Key, Status: status, Seq: 42}
			if !ChildOpen(row, &recorded) {
				t.Fatalf("ChildOpen(%+v, %+v) = false, want a newer reopen to hold its parent", row, recorded)
			}
		})
	}
}

// A fresh close read lists children without sequences. It cannot prove a reopen older than the
// committed close, so the sequenced mirror's close-echo judgement does not apply: ordinary members
// keep the status rules, and roots keep their own record's authority.
func TestAnUnsequencedChildReadKeepsTheStatusAndTreeRules(t *testing.T) {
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
