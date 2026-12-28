package record

import (
	"testing"

	coreflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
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
				waits := childWaits(pass, map[string][]DispatchIssueRow{parent: {row}}, map[string]Issue{child: recorded})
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
			waits := childWaits(pass, map[string][]DispatchIssueRow{parent: {row}}, map[string]Issue{child: recorded})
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

func TestOnlyAFinishedMembersLaterCopyRowIsANextChange(t *testing.T) {
	t.Parallel()
	const parent, child, other = "LEGION-780", "LEGION-781", "LEGION-789"
	for _, tc := range []struct {
		name     string
		recorded *Issue
		row      DispatchIssueRow
		next     bool
	}{
		{name: "a bare done member with a later todo",
			recorded: &Issue{Key: child, Tree: parent, Parent: ParentOf(parent), Phase: phase.Done, Status: DoneStatus, DispatchStatus: DoneStatus, LastDispatchSeq: 40},
			row:      DispatchIssueRow{Key: child, Parent: parent, Status: "todo", Seq: 42}},
		{name: "a bare done member with a later in_progress",
			recorded: &Issue{Key: child, Tree: parent, Parent: ParentOf(parent), Phase: phase.Done, Status: DoneStatus, DispatchStatus: DoneStatus, LastDispatchSeq: 40},
			row:      DispatchIssueRow{Key: child, Parent: parent, Status: "in_progress", Seq: 42}},
		{name: "a member running the next change it opened after delivering",
			recorded: &Issue{Key: child, Tree: parent, Parent: ParentOf(parent), Phase: phase.Implementing, Status: "in_progress", DispatchStatus: "todo",
				Generation: 2, NextChange: 2, LastDispatchSeq: 41},
			row: DispatchIssueRow{Key: child, Parent: parent, Status: "todo", Seq: 42}, next: true},
		{name: "a never-finished member whose copy row advances",
			recorded: &Issue{Key: child, Tree: parent, Parent: ParentOf(parent), Phase: phase.Implementing, Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 40},
			row:      DispatchIssueRow{Key: child, Parent: parent, Status: "in_progress", Seq: 42}},
		{name: "a member whose record says done but stands in no finished phase",
			recorded: &Issue{Key: child, Tree: parent, Parent: ParentOf(parent), Phase: phase.Implementing, Status: DoneStatus, DispatchStatus: DoneStatus, LastDispatchSeq: 40},
			row:      DispatchIssueRow{Key: child, Parent: parent, Status: "todo", Seq: 42}},
		{name: "an unrecorded child", row: DispatchIssueRow{Key: child, Parent: parent, Status: "todo", Seq: 42}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			records := map[string]Issue{}
			if tc.recorded != nil {
				records[child] = *tc.recorded
			}
			working := Issue{Key: parent, Tree: parent, Phase: phase.Implementing, Status: "in_progress"}
			pass := &passChain{issues: []Issue{working}}
			waits := childWaits(pass, map[string][]DispatchIssueRow{parent: {tc.row}}, records)
			open := waits[parent].Open
			if len(open) != 1 || open[0].Key != child || open[0].NextChange != tc.next {
				t.Fatalf("the open children of %s = %+v, want %s open with NextChange %t: only a member that runs the next change "+
					"StartNextChange opened on its merged work is a next change (R22); neither a bare done nor a set of passing attestations "+
					"proves delivery (the owner's ruling of 2026-12-27 19:58:01Z), so such a child stays a plain open child",
					parent, open, child, tc.next)
			}
			for _, wait := range []struct {
				name     string
				wait     *ChildrenWait
				deciding string
				holds    bool
			}{
				{name: "no wait", deciding: "a", holds: !tc.next},
				{name: "this task's wait names it", wait: &ChildrenWait{Owner: TaskID{issue: parent, generation: 1, id: "a"}, Children: []string{child}},
					deciding: "a", holds: true},
				{name: "another task's wait names it", wait: &ChildrenWait{Owner: TaskID{issue: parent, generation: 1, id: "b"}, Children: []string{child}},
					deciding: "a", holds: !tc.next},
				{name: "this task's wait names another child", wait: &ChildrenWait{Owner: TaskID{issue: parent, generation: 1, id: "a"}, Children: []string{other}},
					deciding: "a", holds: !tc.next},
			} {
				deciding := working
				deciding.ChildrenWait = wait.wait
				daemon := len(HoldingChildren(deciding, wait.deciding, open)) > 0
				state := coreflow.State{ChildrenWait: coreflow.ChildrenWait{}}
				if wait.wait != nil {
					state.ChildrenWait = coreflow.ChildrenWait{Owner: wait.wait.Owner.String(), Children: wait.wait.Children}
				}
				for _, c := range open {
					state.OpenChildren = append(state.OpenChildren, coreflow.OpenChild{Key: c.Key, Status: c.Status, NextChange: c.NextChange})
				}
				pure := len(coreflow.HoldingChildren(state, coreflow.Task{ID: wait.deciding})) > 0
				if daemon != wait.holds || pure != wait.holds {
					t.Errorf("%s: %s holds task %s's work in the daemon %t and in the core %t, want %t in both: a child's next change "+
						"interrupts no current task (R22) and holds only the task whose own explicit wait names it (R10), while a child "+
						"that never finished holds as it always did", wait.name, child, wait.deciding, daemon, pure, wait.holds)
				}
			}
		})
	}
}

func TestAMemberWhoseMergeANextChangeActedOnReopensAsANextChange(t *testing.T) {
	t.Parallel()
	const parent, child = "LEGION-780", "LEGION-781"
	delivered := func(dispatched string) *Issue {
		return &Issue{Key: child, Tree: parent, Parent: ParentOf(parent), Phase: phase.Done, Status: DoneStatus, DispatchStatus: dispatched,
			Generation: 2, NextChanges: 1, LastDispatchSeq: 40}
	}
	for _, tc := range []struct {
		name     string
		recorded *Issue
		status   string
		next     bool
	}{
		{name: "its next change ended and closed, the close echoed, with a later todo", recorded: delivered(DoneStatus), status: "todo", next: true},
		{name: "its next change ended and closed, the close not echoed yet, with a later todo", recorded: delivered("testing"), status: "todo", next: true},
		{name: "its next change ended and closed, the close echoed, with a later in_progress", recorded: delivered(DoneStatus), status: "in_progress", next: true},
		{name: "control: a bare done member with a later todo", status: "todo",
			recorded: &Issue{Key: child, Tree: parent, Parent: ParentOf(parent), Phase: phase.Done, Status: DoneStatus, DispatchStatus: DoneStatus, LastDispatchSeq: 40}},
		{name: "control: a re-entered member closed again, whose fresh record counts no next change", status: "todo",
			recorded: &Issue{Key: child, Tree: parent, Parent: ParentOf(parent), Phase: phase.Done, Status: DoneStatus, DispatchStatus: DoneStatus,
				Generation: 2, LastDispatchSeq: 40}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			working := Issue{Key: parent, Tree: parent, Phase: phase.Implementing, Status: "in_progress"}
			row := DispatchIssueRow{Key: child, Parent: parent, Status: tc.status, Seq: 42}
			waits := childWaits(&passChain{issues: []Issue{working}}, map[string][]DispatchIssueRow{parent: {row}}, map[string]Issue{child: *tc.recorded})
			open := waits[parent].Open
			if len(open) != 1 || open[0].Key != child || open[0].NextChange != tc.next {
				t.Fatalf("the open children of %s = %+v, want %s open with NextChange %t: a member whose merge StartNextChange acted on "+
					"(NextChanges %d) reopens as its next change, which retires no parent worker (R22; the owner's ruling of 2026-12-27 "+
					"19:24:56Z), while a bare done stays a plain open child (the owner's ruling of 2026-12-27 19:58:01Z)",
					parent, open, child, tc.next, tc.recorded.NextChanges)
			}
			daemon := len(HoldingChildren(working, "a", open)) > 0
			state := coreflow.State{OpenChildren: []coreflow.OpenChild{{Key: open[0].Key, Status: open[0].Status, NextChange: open[0].NextChange}}}
			pure := len(coreflow.HoldingChildren(state, coreflow.Task{ID: "a"})) > 0
			if daemon == tc.next || pure == tc.next {
				t.Errorf("%s holds the working parent's task in the daemon %t and in the core %t, want %t in both: a delivered member's next "+
					"change interrupts no current task (R22), and a bare done child holds as it always did", child, daemon, pure, !tc.next)
			}
		})
	}
}
