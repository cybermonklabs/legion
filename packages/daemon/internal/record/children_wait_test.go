package record_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	. "github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
)

func TestStoreRoundTripsAParentsChildrenWait(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	since := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	waitedAt := time.Date(2026, 11, 14, 10, 0, 5, 0, time.UTC)

	waiting := issueFixture("LEGION-220")
	waiting.Phase = phase.AwaitingChildren
	waiting.ChildrenWait = &ChildrenWait{Start: phase.Implementing, Task: "merge the base and finish",
		Reason: "a child of it is open", Since: since, Children: []string{"LEGION-230", "LEGION-231"}}
	waiting.ChildrenWaitedAt = &waitedAt

	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, waiting, waiting.Phase)
		got, err := records.Issue(ctx, tx, waiting.Key)
		must(t, err)
		if got.Phase != phase.AwaitingChildren {
			t.Fatalf("phase = %s, want awaiting_children", got.Phase)
		}
		if got.ChildrenWait == nil {
			t.Fatalf("the held start reads back nil, want it kept with the phase")
		}
		w := got.ChildrenWait
		if w.Start != phase.Implementing || w.Task != waiting.ChildrenWait.Task ||
			w.Reason != waiting.ChildrenWait.Reason || !w.Since.Equal(since) || !slices.Equal(w.Children, waiting.ChildrenWait.Children) {
			t.Fatalf("held start = %+v, want %+v", w, waiting.ChildrenWait)
		}
		if got.ChildrenWaitedAt == nil || !got.ChildrenWaitedAt.Equal(waitedAt) {
			t.Fatalf("children waited at = %v, want %s", got.ChildrenWaitedAt, waitedAt)
		}
	})

	returned := waiting
	returned.Phase = phase.Implementing
	returned.ChildrenWait = nil
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, returned, returned.Phase)
		got, err := records.Issue(ctx, tx, returned.Key)
		must(t, err)
		if got.ChildrenWait != nil {
			t.Fatalf("held start after the return = %+v, want nil", got.ChildrenWait)
		}
		if got.ChildrenWaitedAt == nil || !got.ChildrenWaitedAt.Equal(waitedAt) {
			t.Fatalf("after the return children_waited_at = %v, want it to outlive the phase", got.ChildrenWaitedAt)
		}
	})

	plain := issueFixture("LEGION-221")
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, plain, plain.Phase)
		got, err := records.Issue(ctx, tx, plain.Key)
		must(t, err)
		if got.ChildrenWait != nil || got.ChildrenWaitedAt != nil {
			t.Fatalf("a plain issue = %+v, want no held start and no wait mark", got)
		}
	})
}

// E6 (f4630431) ran this cycle through blocker-merge evidence at :108-136: a merged pull request
// of the ancestor read by NewStoreWithBlockerMerges ended the cycle, a newer mirror of the
// ancestor lost that read, the dependent's AcceptBlockerMerges ended it again, and a new
// generation of the dependent and a reopened ancestor read lost it. That reader is not in this
// tree: NewStoreWithBlockerMerges, PutBlockerMergeReads, AcceptBlockerMerges, BlockerMerge and
// BlockerPull are absent here, in the tree's own parent d7bae069 and in its base ace8374a, so it
// was never this tree's and its acceptance and loss are not ported. What this tree still judges a
// cycle by is the ancestor's own record, so the loss across a reopen and a new generation is
// tested at that boundary.
func TestChildrenFirstDoesNotNameAFinishedAncestorAsACycle(t *testing.T) {
	t.Parallel()
	ctx, st := t.Context(), migratedStore(t)
	const parent, child = "LEGION-220", "LEGION-230"
	const project = "LEGION"
	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		ancestor, dependent := issueFixture(parent), issueFixture(child)
		ancestor.Parent, dependent.Parent, dependent.Tree = nil, ParentOf(parent), parent
		dependent.LastDispatchSeq, dependent.Phase = 1, phase.Admitted
		must(t, recordtest.WriteIssue(ctx, tx, records, dependent))
		must(t, records.PutDispatchIssue(ctx, tx, DispatchReading{Key: parent, Project: project,
			Seq: 1, Status: Carry("in_progress")}))
		must(t, records.PutDispatchIssue(ctx, tx, DispatchReading{Key: child, Project: project,
			Seq: 1, Status: Carry("todo"), Parent: Carry(parent), Blockers: Carry([]string{parent})}))
		readCycle := func(want string) {
			t.Helper()
			children, err := records.DispatchChildren(ctx, tx, []string{parent})
			must(t, err)
			waits, err := OpenChildWaits(ctx, tx, records, project, []Issue{ancestor}, children, nil)
			must(t, err)
			open := waits[parent].Open
			if len(open) != 1 || open[0].Key != child || open[0].Cycle != want {
				t.Fatalf("open children = %+v, want %s with cycle %q", open, child, want)
			}
		}
		readCycle(parent)
		// No acceptance here is keyed to the dependent's generation, so its new generation keeps
		// the cycle named rather than hiding it.
		dependent.Generation++
		must(t, recordtest.WriteIssue(ctx, tx, records, dependent))
		readCycle(parent)
		ancestor.Status = DoneStatus
		readCycle("")
		// The ancestor's finish is no evidence past its reopen: once it runs again, the child's
		// block on it is a cycle again.
		ancestor.Status, ancestor.Generation = "in_progress", ancestor.Generation+1
		readCycle(parent)
	})
}

func TestSetChildrenWaitMarksTheMoveIntoTheWaitAlone(t *testing.T) {
	t.Parallel()
	earlier := time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)
	moved := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	issue := issueFixture("LEGION-222")
	issue.Phase, issue.ChildrenWaitedAt = phase.Implementing, &earlier

	wait := ChildrenWait{Start: phase.Implementing, Task: "finish it", Reason: "a child of it is open", Since: moved, Children: []string{"LEGION-230"}}
	issue.SetChildrenWait(&wait)
	if issue.ChildrenWait != &wait || issue.ChildrenWaitedAt == nil || !issue.ChildrenWaitedAt.Equal(moved) {
		t.Fatalf("after the move into the wait: wait %+v, waited at %v; want the wait, at %s", issue.ChildrenWait, issue.ChildrenWaitedAt, moved)
	}
	issue.Phase = phase.Testing

	kept := wait
	kept.Since, kept.Children = moved.Add(time.Hour), []string{"LEGION-230", "LEGION-231"}
	issue.SetChildrenWait(&kept)
	if issue.ChildrenWait != &kept || !issue.ChildrenWaitedAt.Equal(moved) {
		t.Fatalf("after a child was added: wait %+v, waited at %v; want the wait with both children, still at %s", issue.ChildrenWait, issue.ChildrenWaitedAt, moved)
	}

	issue.SetChildrenWait(nil)
	if issue.ChildrenWait != nil || !issue.ChildrenWaitedAt.Equal(moved) {
		t.Fatalf("after the clear: wait %+v, waited at %v; want none, still at %s", issue.ChildrenWait, issue.ChildrenWaitedAt, moved)
	}
}

func TestAwaitingChildrenHoldsNoSlotIsNotAtWorkAndCarriesItsRun(t *testing.T) {
	t.Parallel()
	waiting := Issue{Key: "LEGION-231", Tree: "LEGION-230", Project: "LEGION", Phase: phase.AwaitingChildren,
		Status: "in_progress", Parent: ParentOf("LEGION-230")}
	if MainRule.PhaseKeepsSlot(phase.AwaitingChildren) {
		t.Errorf("PhaseKeepsSlot(awaiting_children) = true, want false: a parent waiting on its children holds no slot")
	}
	if KeepsSlot(waiting) {
		t.Errorf("KeepsSlot = true, want false: the phase keeps none of the cap's slots")
	}
	if AtWork(waiting, TreeGate{}) {
		t.Errorf("AtWork(awaiting_children) = true, want false: no worker of it has work in the phase")
	}
	if !waiting.CarriesRun() {
		t.Errorf("CarriesRun = false, want true: a parent in awaiting_children started a phase")
	}
}
