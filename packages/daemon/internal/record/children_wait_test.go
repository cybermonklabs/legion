package record_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// A parent's wait on its open children round-trips whole: the held start it keeps in
// awaiting_children (its phase, task, reason, when the wait began and the children that held it),
// and the mark that outlives the phase, when the last wait began. Leaving the phase takes the held
// start with it and keeps the outliving mark; a plain issue carries neither.
func TestStoreRoundTripsAParentsChildrenWait(t *testing.T) {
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

	// A parent that returned from the wait keeps the outliving mark and carries no held start: the
	// return clears the held-start columns, the children among them.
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

func TestReadingAChildWaitDoesNotInventATerminalReportFence(t *testing.T) {
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	since := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	earlier := since.Add(-time.Hour)
	for _, tc := range []struct {
		name   string
		start  phase.Phase
		stored *time.Time
		want   *time.Time
	}{
		{name: "retro without an earlier fence", start: phase.Retro},
		{name: "merge without an earlier fence", start: phase.Merging},
		{name: "terminal wait preserves an earlier fence", start: phase.Retro, stored: &earlier, want: &earlier},
		{name: "legacy nonterminal wait uses its start as the fence", start: phase.Implementing, want: &since},
	} {
		t.Run(tc.name, func(t *testing.T) {
			waiting := issueFixture("LEGION-220")
			waiting.Phase = phase.AwaitingChildren
			waiting.ChildrenWait = &ChildrenWait{Start: tc.start, Task: "finish the widget", Reason: "a child is open", Since: since}
			inTx(t, st, func(tx pgx.Tx) {
				seedAt(t, tx, waiting, waiting.Phase)
				// Some older rows have no explicit fence. An absent fence on a terminal row
				// means reports from work that already ran remain eligible.
				_, err := tx.Exec(ctx, `update issues set children_waited_at = $2 where key = $1`, waiting.Key, tc.stored)
				must(t, err)
				got, err := records.Issue(ctx, tx, waiting.Key)
				must(t, err)
				if got.ChildrenWait == nil || got.ChildrenWait.Start != tc.start || !got.ChildrenWait.Since.Equal(since) {
					t.Fatalf("the saved %s start read back as %+v", tc.start, got.ChildrenWait)
				}
				if at := got.ChildrenWaitedAt; (at == nil) != (tc.want == nil) || (tc.want != nil && !at.Equal(*tc.want)) {
					t.Fatalf("children_waited_at for %s = %v, want %v", tc.start, at, tc.want)
				}
			})
		})
	}
}

func TestChildrenFirstDoesNotNameAFinishedAncestorAsACycle(t *testing.T) {
	ctx, st := t.Context(), migratedStore(t)
	const parent, child = "LEGION-220", "LEGION-230"
	const project, repo = "LEGION", "acme/widgets"
	at := time.Unix(100, 0).UTC()
	now := at
	records := NewStoreWithBlockerMerges(project, time.Minute, func() time.Time { return now })
	inTx(t, st, func(tx pgx.Tx) {
		ancestor, dependent := issueFixture(parent), issueFixture(child)
		ancestor.Parent, dependent.Parent, dependent.Tree = nil, ParentOf(parent), parent
		dependent.LastDispatchSeq, dependent.Phase = 1, phase.Admitted
		must(t, recordtest.WriteIssue(ctx, tx, records, dependent))
		mirrorParent := func(seq int64, status string) {
			t.Helper()
			must(t, records.PutDispatchIssue(ctx, tx, DispatchReading{Key: parent, Project: project,
				Seq: seq, Status: Carry(status)}))
		}
		mirrorParent(1, "in_progress")
		must(t, records.PutDispatchIssue(ctx, tx, DispatchReading{Key: child, Project: project,
			Seq: 1, Status: Carry("todo"), Parent: Carry(parent), Blockers: Carry([]string{parent})}))
		readCycle := func(store Store, want string) {
			t.Helper()
			children, err := store.DispatchChildren(ctx, tx, []string{parent})
			must(t, err)
			waits, err := OpenChildWaits(ctx, tx, store, project, []Issue{ancestor}, children, nil)
			must(t, err)
			open := waits[parent].Open
			if len(open) != 1 || open[0].Key != child || open[0].Cycle != want {
				t.Fatalf("open children = %+v, want %s with cycle %q", open, child, want)
			}
		}
		readCycle(records, parent)
		must(t, records.PutBlockerMergeReads(ctx, tx, []BlockerMerge{{
			Issue: parent, Seq: 1, ReadAt: at, Known: true, Repo: repo, CreatedAt: at.Add(-time.Minute),
			Pulls: []BlockerPull{{Repo: repo, HeadRepo: repo, Number: 1, Branch: "feature/one", Base: "main",
				DefaultBranch: "main", State: PullRequestMerged, Attributed: true,
				CreatedAt: at.Add(-time.Minute), MergedAt: at, ClosedAt: at}},
		}}))
		readCycle(records, "")
		readCycle(NewStore(), parent)
		mirrorParent(2, "in_progress")
		readCycle(records, parent)
		_, err := records.AcceptBlockerMerges(ctx, tx, child, dependent.Generation, "merge", []string{parent})
		must(t, err)
		readCycle(records, "")
		readCycle(NewStore(), parent)
		dependent.Generation++
		must(t, recordtest.WriteIssue(ctx, tx, records, dependent))
		readCycle(records, parent)
		mirrorParent(3, DoneStatus)
		readCycle(records, "")

		now = at.Add(time.Second)
		mirrorParent(4, "in_progress")
		must(t, records.PutBlockerMergeReads(ctx, tx, []BlockerMerge{{
			Issue: parent, Seq: 4, ReadAt: now, Known: true, Repo: repo, Reopened: []time.Time{now},
		}}))
		readCycle(records, parent)
		ancestor.Status = DoneStatus
		readCycle(NewStore(), "")
	})
}

// SetChildrenWait is the one writer of a parent's wait on its children. A wait written on an issue
// that holds none is a move into it, so the mark that outlives the phase takes the wait's moment; a
// wait written where the parent waits already, which adds a child, and a clear leave the mark as it
// stands, whatever phase the issue stands in: a copy of a waiting parent read for another of its
// tasks stands where that task stands. The faults it catches are a move that leaves the mark of an
// earlier wait (its control: the mark written only where none stood before), and a child added or
// a clear that moves the mark, which would let the workflow core's leftItsPhase take a completion of a phase the wait
// stopped (its controls: the mark written at every write of a wait, and the mark written wherever
// the issue stands outside awaiting_children, under which the copy at testing moves it).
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
	// A copy of the waiting parent read for another of its tasks, which stands at testing.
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

// A parent in awaiting_children holds none of the cap's slots, reads as not at work, and carries
// its run. The three reads are what admit's releaseSlots, blockers.waitsOf and the engine's close
// read of the phase, and the one thing that must be true of each is stated here.
func TestAwaitingChildrenHoldsNoSlotIsNotAtWorkAndCarriesItsRun(t *testing.T) {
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
