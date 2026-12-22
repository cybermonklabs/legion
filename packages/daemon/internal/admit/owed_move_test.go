package admit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The destination parent may still belong to a different tree in the record. An owed move must
// follow the parent once its own link, or its ancestor's link, reaches the workflow, not first join
// the old destination tree and then move again with that parent's subtree.
func TestAnOwedMemberMoveWaitsForPendingFactsOfItsDestination(t *testing.T) {
	t.Parallel()
	const source, member, ancestor, finalTree = "LEGION-600", "LEGION-601", "LEGION-170", "LEGION-800"
	for _, key := range []string{liveTreeChild, ancestor} {
		t.Run(key, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 4)
			seedClosedTreeAndItsTaker(t, pool)
			seedOpenTree(t, pool, finalTree)
			root := closedRoot(source, 2)
			root.LingerUntil = new(fixedNow.Add(time.Hour))
			putIssue(t, pool, root)
			for _, row := range []struct{ key, tree, parent string }{
				{member, source, source}, {ancestor, liveTree, liveTree}, {liveTreeChild, liveTree, ancestor},
			} {
				stored := treeMember(row.key, row.tree, row.parent, "E1", 1)
				stored.Phase, stored.Status, stored.DispatchStatus = phase.Done, "backlog", "backlog"
				putIssue(t, pool, stored)
			}
			observeParent(t, pool, admission, member, liveTreeChild)
			if got := issue(t, pool, member); got.Tree != source || intake.ParentKey(got.Parent) != liveTreeChild {
				t.Fatalf("premise: %s in %s beneath %s, want a move still owed from %s under %s", member, got.Tree, intake.ParentKey(got.Parent), source, liveTreeChild)
			}
			listing := []dispatch.IssueSummary{{Key: key, LastSeq: 2, Parent: new(string(finalTree)), Status: "backlog",
				Title: key, Rank: "E1", HandedOver: true, ResolvedRepo: closedTreeRepo}}
			pending := intake.ListedIssue(listing[0])
			inTx(t, pool, func(tx pgx.Tx) {
				if err := blockers.Reconcile(t.Context(), tx, record.NewStore(), testProject, listing); err != nil {
					t.Fatal(err)
				}
				if err := admission.engine.StageDispatchSummaries(t.Context(), tx, []intake.DispatchIssue{pending}); err != nil {
					t.Fatal(err)
				}
			})
			reconcileWithPosition(t, pool, admission, listing, 10, 1, false)
			if !admission.HoldsIssue(key) {
				t.Fatalf("premise: destination issue %s was not held by the listing", key)
			}
			root.LingerUntil = new(fixedNow.Add(-time.Minute))
			putIssue(t, pool, root)
			applyUnsettled(t, pool, "catch-up", "release-source", intake.CatchUpApplied{Issue: finalTree}, admission.engine)
			if got := issue(t, pool, member); got.Tree != source {
				t.Fatalf("%s moved to %s before destination issue %s applied its link; want it still in %s", member, got.Tree, key, source)
			}

			pending.Type, pending.PersonActor = "issue.updated", "operator"
			applyUnsettled(t, pool, "dispatch", "new-destination-link", pending,
				blockers.NewMirror(record.NewStore(), testProject), admission.engine, admission)
			if got := issue(t, pool, member); got.Tree != finalTree || got.Generation != 1 {
				t.Fatalf("%s in %s at generation %d, want it in %s at generation 1", member, got.Tree, got.Generation, finalTree)
			}
			if notes := joinedNotices(t, pool, member); len(notes) != 1 || notes[0] != member+" joined the tree of "+finalTree+" from the closed tree of "+source {
				t.Fatalf("%s got join notices %v, want one direct move to %s", member, notes, finalTree)
			}
		})
	}
}

// A parent link a member's own event commits while something holds the move back is decided again
// once that hold ends, not only at the member's next event: a slot of the moving subtree, which the
// same pass frees after the event, its old tree's linger running out or ended by a reopen of its old
// root, its new tree going live, and its new parent's first record. Each of these trees gives up the
// member with the records beneath it, and each moved issue keeps its generation. The member out of
// the pass's own reads (record.Store.LiveIssues), at done in backlog, moves all the same.
func TestAMemberMoveHeldBackIsDecidedAgainWhenTheHoldEnds(t *testing.T) {
	t.Parallel()
	const source, member, child, target = "LEGION-600", "LEGION-601", "LEGION-602", "LEGION-800"
	// sourceRoot is the tree member and child stand in: parked, or closed, with its linger running
	// until until.
	sourceRoot := func(parked bool, until time.Time) record.Issue {
		root := closedRoot(source, 2)
		if parked {
			root.Status, root.DispatchStatus = "backlog", "backlog"
		}
		root.LingerUntil = &until
		return root
	}
	// seed records sourceRoot's tree with member under its root and child under member, beside the
	// live tree that takes members, and answers the two records as they stand.
	seed := func(t *testing.T, pool *pgxpool.Pool, root record.Issue) map[string]record.Issue {
		t.Helper()
		seedClosedTreeAndItsTaker(t, pool)
		putIssue(t, pool, root)
		putIssue(t, pool, treeMember(member, source, source, "E1", 1))
		putIssue(t, pool, treeMember(child, source, member, "E2", 1))
		return snapshot(t, pool, member, child)
	}
	slotted := func(t *testing.T, pool *pgxpool.Pool, key string) {
		t.Helper()
		inTx(t, pool, func(tx pgx.Tx) {
			if err := record.NewStore().PutSlot(context.Background(), tx, record.Slot{Issue: key, Index: 1, AdmittedAt: fixedNow}); err != nil {
				t.Fatalf("seed the slot of %s: %v", key, err)
			}
		})
	}
	// standsIn fails the test unless each of keys stands in tree at the generation before held.
	standsIn := func(t *testing.T, pool *pgxpool.Pool, tree string, before map[string]record.Issue, keys ...string) {
		t.Helper()
		for _, key := range keys {
			if got := issue(t, pool, key); got.Tree != tree || got.Generation != before[key].Generation {
				t.Fatalf("%s stands in the tree of %s at generation %d, want the tree of %s at generation %d", key, got.Tree, got.Generation, tree, before[key].Generation)
			}
		}
	}
	joined := func(t *testing.T, pool *pgxpool.Pool, tree, from string) {
		t.Helper()
		if want := member + " joined the tree of " + tree + " from " + from; !slices.Contains(joinedNotices(t, pool, member), want) {
			t.Fatalf("the placement notices of %s = %q, want one naming both trees: %q", member, joinedNotices(t, pool, member), want)
		}
	}
	ended := fixedNow.Add(-time.Minute)

	t.Run("a slot beneath the parked member, which the same pass frees", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		before := seed(t, pool, sourceRoot(true, ended))
		slotted(t, pool, child)
		observeParent(t, pool, admission, member, liveTree)
		standsIn(t, pool, liveTree, before, member, child)
		joined(t, pool, liveTree, "the parked tree of "+source)
		if holdsSlot(t, pool, child) {
			t.Fatalf("%s still holds its slot after it moved", child)
		}
	})

	t.Run("the closed member's own slot, which the same pass frees", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		before := seed(t, pool, sourceRoot(false, ended))
		slotted(t, pool, member)
		observeParent(t, pool, admission, member, liveTree)
		standsIn(t, pool, liveTree, before, member, child)
		joined(t, pool, liveTree, "the closed tree of "+source)
	})

	for _, parked := range []bool{true, false} {
		from := map[bool]string{true: "the parked tree of " + source, false: "the closed tree of " + source}[parked]
		t.Run("its old tree's linger running out, "+from, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 2)
			root := sourceRoot(parked, fixedNow.Add(time.Hour))
			before := seed(t, pool, root)
			observeParent(t, pool, admission, member, liveTree)
			standsIn(t, pool, source, before, member, child)

			root.LingerUntil = &ended
			putIssue(t, pool, root)
			applyFact(t, pool, admission, "linger-ends", intake.LingerExpired{Issue: source, Generation: root.Generation})

			standsIn(t, pool, liveTree, before, member, child)
			joined(t, pool, liveTree, from)
		})
	}

	t.Run("its new tree going live", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		before := seed(t, pool, sourceRoot(true, ended))
		putIssue(t, pool, closedRoot(target, 1))
		observeParent(t, pool, admission, member, target)
		standsIn(t, pool, source, before, member, child)

		// A person's todo re-admits the closed root whose work never merged, which puts it in the
		// waiting line: its tree is live from then on.
		confirmNeverMerged(t, pool, target)
		apply(t, pool, admission, "target-todo", intake.DispatchIssue{Key: target, ResolvedRepo: closedTreeRepo, Seq: 2, Type: "issue.updated",
			Status: "todo", Title: target, Rank: "C", HandedOver: true}, admission.engine)
		if got := issue(t, pool, target); got.Generation != 2 || got.LingerUntil != nil {
			t.Fatalf("%s after the todo = %#v, want it re-admitted at generation 2: the premise of this case", target, got)
		}
		applyFact(t, pool, admission, "tick", intake.ControllerTick{})

		standsIn(t, pool, target, before, member, child)
		joined(t, pool, target, "the parked tree of "+source)
	})

	// parkedAtDone records member and child at done in backlog under sourceRoot's tree: records the
	// pass leaves out of its own reads, which only a decision outside that read can move.
	parkedAtDone := func(t *testing.T, pool *pgxpool.Pool, root record.Issue) map[string]record.Issue {
		t.Helper()
		seedClosedTreeAndItsTaker(t, pool)
		putIssue(t, pool, root)
		for _, row := range []struct{ key, parent string }{{member, source}, {child, member}} {
			done := treeMember(row.key, source, row.parent, "E1", 1)
			done.Phase, done.Status, done.DispatchStatus = phase.Done, "backlog", "backlog"
			putIssue(t, pool, done)
		}
		return snapshot(t, pool, member, child)
	}

	t.Run("its new tree going live, with the member out of the pass's reads", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		before := parkedAtDone(t, pool, sourceRoot(true, ended))
		putIssue(t, pool, closedRoot(target, 1))
		observeParent(t, pool, admission, member, target)
		standsIn(t, pool, source, before, member, child)

		confirmNeverMerged(t, pool, target)
		apply(t, pool, admission, "target-todo", intake.DispatchIssue{Key: target, ResolvedRepo: closedTreeRepo, Seq: 2, Type: "issue.updated",
			Status: "todo", Title: target, Rank: "C", HandedOver: true}, admission.engine)

		standsIn(t, pool, target, before, member, child)
		joined(t, pool, target, "the parked tree of "+source)
		if got := issue(t, pool, child); got.Status != "backlog" || got.Parent == nil || *got.Parent != member {
			t.Fatalf("%s after the move = %#v, want it in backlog beneath %s", child, got, member)
		}
	})

	t.Run("a reopen of its old root, which ends the linger, with the member out of the pass's reads", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		root := sourceRoot(false, fixedNow.Add(time.Hour))
		before := parkedAtDone(t, pool, root)
		observeParent(t, pool, admission, member, liveTree)
		standsIn(t, pool, source, before, member, child)

		confirmNeverMerged(t, pool, source)
		apply(t, pool, admission, "source-todo", intake.DispatchIssue{Key: source, ResolvedRepo: closedTreeRepo, Seq: 2, Type: "issue.updated",
			Status: "todo", Title: source, Rank: "C", HandedOver: true}, admission.engine)
		if got := issue(t, pool, source); got.LingerUntil != nil {
			t.Fatalf("%s after the todo = %#v, want its linger ended by the reopen: the premise of this case", source, got)
		}

		standsIn(t, pool, liveTree, before, member, child)
		joined(t, pool, liveTree, "the tree of "+source)
	})

	t.Run("its new parent's first record", func(t *testing.T) {
		const parent = "LEGION-170"
		pool := migratedPool(t)
		admission := quiet(t, 2)
		before := seed(t, pool, sourceRoot(false, ended))
		observeParent(t, pool, admission, member, parent)
		standsIn(t, pool, source, before, member, child)

		// The new parent's own todo records it as a child of the live tree.
		apply(t, pool, admission, "parent-todo", intake.DispatchIssue{Key: parent, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
			Status: "todo", Title: parent, Parent: liveTree, Rank: "A2"}, admission.engine)
		if got := maybeIssue(t, pool, parent); got == nil || got.Tree != liveTree {
			t.Fatalf("%s after its todo = %#v, want it recorded in the tree of %s: the premise of this case", parent, got, liveTree)
		}

		standsIn(t, pool, liveTree, before, member, child)
		if got := issue(t, pool, member); got.Parent == nil || *got.Parent != parent {
			t.Fatalf("%s's parent after the move = %v, want %s", member, got.Parent, parent)
		}
		joined(t, pool, liveTree, "the closed tree of "+source)
	})

	// The close moves the subtree after ending its old run. The implementer waits for its open
	// child in the new tree, and neither issue is handed over as a root.
	t.Run("its old tree's linger closing over a run of the member", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		root := sourceRoot(false, fixedNow.Add(time.Hour))
		seedClosedTreeAndItsTaker(t, pool)
		putIssue(t, pool, root)
		working := treeMember(member, source, source, "E1", 2)
		working.Phase, working.Status, working.DispatchStatus = phase.Implementing, "in_progress", "in_progress"
		putIssue(t, pool, working)
		seedOwnersPlan(t, pool, member, source, 2, record.PlanTask{State: record.TaskRunning})
		putIssue(t, pool, treeMember(child, source, member, "E2", 1))
		before := snapshot(t, pool, member, child)
		if open := openRuns(t, pool, member); len(open) != 1 {
			t.Fatalf("%s at implementing has %d runs open, want its implementer's one: the premise of this case", member, len(open))
		}
		observeParent(t, pool, admission, member, liveTree)
		standsIn(t, pool, source, before, member, child)
		// The restart's child gate reads Dispatch's copy, not just the member's stored subtree.
		spMirror(t, pool, child, "todo", member, before[child].LastDispatchSeq)

		root.LingerUntil = &ended
		putIssue(t, pool, root)
		applyFact(t, pool, admission, "linger-ends", intake.LingerExpired{Issue: source, Generation: root.Generation})

		if writes := dispatchWrites(t, pool, member, child); writes != 0 {
			t.Fatalf("the close queued %d Dispatch status writes for %s and %s, want none: neither is handed over as a root of its own", writes, member, child)
		}
		if got := issue(t, pool, member); got.Phase != phase.AwaitingChildren || got.ChildrenWait == nil ||
			got.ChildrenWait.Start != phase.Implementing || !slices.Contains(got.ChildrenWait.Children, child) {
			t.Fatalf("%s at %s holds %+v; want its implementing start to wait on %s", member, got.Phase, got.ChildrenWait, child)
		}
		if rows := handoverRows(t, pool); rows != 0 {
			t.Fatalf("hand-over fences after the close = %d, want none: the moved issues are no roots of their own", rows)
		}
		standsIn(t, pool, liveTree, before, member, child)
		joined(t, pool, liveTree, "the closed tree of "+source)
	})
}

// A later Dispatch fact can still be due when a boot lists the member's newer row. Neither an
// unrelated catch-up settle nor an older event may follow the now-unblocked old link first.
func TestAnOwedMemberMoveWaitsForTheFactsItsBootListingSaw(t *testing.T) {
	t.Parallel()
	const source, member, child = "LEGION-600", "LEGION-601", "LEGION-602"
	for _, tc := range []struct {
		name, pending, parent, tree string
		readOnly                    bool
	}{
		{name: "no pending fact", tree: liveTree},
		{name: "a comment alone raised the mirror sequence", tree: liveTree, readOnly: true},
		{name: "a newer link", pending: member, parent: source, tree: source},
		{name: "a newer fact on the same link", pending: member, parent: liveTreeChild, tree: liveTree},
		{name: "a newer fact on a descendant", pending: child, parent: member, tree: liveTree},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 2)
			seedClosedTreeAndItsTaker(t, pool)
			root := closedRoot(source, 2)
			root.LingerUntil = new(fixedNow.Add(time.Hour))
			putIssue(t, pool, root)
			for _, row := range []struct{ key, parent string }{{member, source}, {child, member}} {
				done := treeMember(row.key, source, row.parent, "E1", 1)
				done.Phase, done.Status, done.DispatchStatus = phase.Done, "backlog", "backlog"
				putIssue(t, pool, done)
			}
			observeParent(t, pool, admission, member, liveTreeChild)
			if got := issue(t, pool, member); got.Tree != source || got.Parent == nil || *got.Parent != liveTreeChild {
				t.Fatalf("premise: %s in %s under %v, want it in %s owing a move under %s", member, got.Tree, got.Parent, source, liveTreeChild)
			}

			var pending intake.DispatchIssue
			if tc.pending != "" {
				summary := dispatch.IssueSummary{Key: tc.pending, LastSeq: 4, Parent: &tc.parent,
					Status: "backlog", Title: "dispatch updated", Rank: "E1", HandedOver: true, ResolvedRepo: closedTreeRepo}
				listing := []dispatch.IssueSummary{summary}
				pending = intake.ListedIssue(summary)
				inTx(t, pool, func(tx pgx.Tx) {
					if err := blockers.Reconcile(t.Context(), tx, record.NewStore(), testProject, listing); err != nil {
						t.Fatal(err)
					}
					if err := admission.engine.StageDispatchSummaries(t.Context(), tx, []intake.DispatchIssue{pending}); err != nil {
						t.Fatal(err)
					}
				})
				reconcileWithPosition(t, pool, admission, listing, 10, 2, false)
				if !admission.HoldsIssue(tc.pending) {
					t.Fatalf("premise: the listing did not hold %s behind the Dispatch consumer", tc.pending)
				}
				pending.Type, pending.PersonActor = "issue.updated", "operator"
			}
			root.LingerUntil = new(fixedNow.Add(-time.Minute))
			putIssue(t, pool, root)
			if tc.readOnly {
				// The periodic controller read sees a newer last sequence because the member
				// got a comment. No issue event or held summary is due for that sequence.
				parent := liveTreeChild
				observed := blockers.Observed(testProject, dispatch.IssueSummary{
					Key: member, LastSeq: 4, Parent: &parent, Status: "backlog", Rank: "E1", HandedOver: true,
				})
				applyUnsettled(t, pool, "controller", "mirror-read", intake.ControllerTick{Observed: []intake.IssueStatus{observed}},
					blockers.NewMirror(record.NewStore(), testProject), admission.engine)
				if got := issue(t, pool, member); got.LastDispatchSeq != 2 || admission.HoldsIssue(member) {
					t.Fatalf("premise: record sequence %d, held summary %t; a read of a comment's sequence is not a pending issue fact",
						got.LastDispatchSeq, admission.HoldsIssue(member))
				}
			} else {
				applyUnsettled(t, pool, "catch-up", "unrelated", intake.CatchUpApplied{Issue: liveTree}, admission.engine)
			}

			if tc.pending != "" {
				stillOwed := func(when string) {
					t.Helper()
					if got := issue(t, pool, member); got.Tree != source {
						t.Fatalf("%s moved to %s %s while %s's event was still pending; want it in %s", member, got.Tree, when, tc.pending, source)
					}
				}
				stillOwed("at the unrelated settle")
				older := pending
				older.Key, older.Parent, older.Seq, older.Title = member, liveTreeChild, 3, member
				applyUnsettled(t, pool, "dispatch", "older", older,
					blockers.NewMirror(record.NewStore(), testProject), admission.engine, admission)
				stillOwed("at the older event")
				applyUnsettled(t, pool, "dispatch", "listed-event", pending,
					blockers.NewMirror(record.NewStore(), testProject), admission.engine, admission)
				if got := issue(t, pool, tc.pending); got.LastDispatchSeq != pending.Seq {
					t.Fatalf("%s's applied sequence = %d, want the pending event's %d", tc.pending, got.LastDispatchSeq, pending.Seq)
				}
			}
			for _, key := range []string{member, child} {
				if got := issue(t, pool, key); got.Tree != tc.tree {
					t.Fatalf("%s stands in the tree of %s, want %s", key, got.Tree, tc.tree)
				}
			}
		})
	}
}

// A pass decides again only a move a member's own event committed and something held back: the
// child beneath a member its parked tree handed over to Legion, as a root of its own, moved no link
// of its own, so it stays in the parked tree for that tree's later close or re-admission, though
// its Dispatch parent now stands in a live tree.
func TestAPassMovesNoMemberWhoseOwnLinkNeverMoved(t *testing.T) {
	t.Parallel()
	const source, handed, child = "LEGION-600", "LEGION-601", "LEGION-602"
	pool := migratedPool(t)
	admission := quiet(t, 2)
	root := closedRoot(source, 2)
	root.Status, root.DispatchStatus = "backlog", "backlog"
	putIssue(t, pool, root)
	// The parked tree's close handed this member over: re-admitted as a root of its own.
	own := treeMember(handed, handed, source, "E1", 3)
	own.HandedOverFrom = source
	putIssue(t, pool, own)
	putIssue(t, pool, treeMember(child, source, handed, "E2", 1))
	before := snapshot(t, pool, child)

	applyFact(t, pool, admission, "tick", intake.ControllerTick{})

	if got := issue(t, pool, child); got.Tree != source || got.Generation != before[child].Generation {
		t.Fatalf("%s after the pass stands in the tree of %s at generation %d, want the parked tree of %s at generation %d: no move of its own was held back",
			child, got.Tree, got.Generation, source, before[child].Generation)
	}
}

// A live or closed tree gives up a member a committed link moves together with every record beneath
// it, as a parked tree does, each at its own generation and in its own place beneath the member; a
// sibling stays. A run open of a record beneath the member holds the whole move until that run
// closes, here at its owner's stop of its task, as a run of the member's own does.
func TestAMemberMovesWithTheRecordsBeneathItFromALiveOrClosedTree(t *testing.T) {
	t.Parallel()
	const source, member, child, grandchild, sibling = "LEGION-600", "LEGION-601", "LEGION-602", "LEGION-603", "LEGION-604"
	// seed records the source tree, live (a root on a slot of its own) or closed, with member under
	// its root, child under member, grandchild under child and sibling under the root, and answers
	// the four records as they stand.
	seed := func(t *testing.T, pool *pgxpool.Pool, live bool) map[string]record.Issue {
		t.Helper()
		seedClosedTreeAndItsTaker(t, pool)
		if live {
			seedSlotted(t, pool, source, "E")
		} else {
			putIssue(t, pool, closedRoot(source, 2))
		}
		for _, row := range []struct {
			key, parent, rank, status string
			generation                uint64
		}{
			{member, source, "E1", "backlog", 2},
			{child, member, "E2", record.DoneStatus, 3},
			{grandchild, child, "E3", "backlog", 1},
		} {
			stored := treeMember(row.key, source, row.parent, row.rank, row.generation)
			stored.Phase, stored.Status, stored.DispatchStatus = phase.Done, row.status, row.status
			putIssue(t, pool, stored)
		}
		putIssue(t, pool, treeMember(sibling, source, source, "E4", 1))
		return snapshot(t, pool, member, child, grandchild, sibling)
	}
	// moved fails the test unless member, child and grandchild stand in the live tree at their
	// generations before, each beneath its own parent, and sibling stands where it stood.
	moved := func(t *testing.T, pool *pgxpool.Pool, before map[string]record.Issue, from string) {
		t.Helper()
		for _, want := range []struct{ key, parent string }{{member, liveTree}, {child, member}, {grandchild, child}} {
			if got, was := issue(t, pool, want.key), before[want.key]; got.Tree != liveTree || got.Generation != was.Generation {
				t.Fatalf("%s = %#v, want it in the tree of %s at its generation %d", want.key, got, liveTree, was.Generation)
			} else if got.Parent == nil || *got.Parent != want.parent {
				t.Fatalf("%s's parent = %v, want %s", want.key, got.Parent, want.parent)
			}
		}
		if got := issue(t, pool, sibling); got.Tree != source || got.Generation != before[sibling].Generation {
			t.Fatalf("%s after the move stands in the tree of %s at generation %d, want the tree of %s at generation %d",
				sibling, got.Tree, got.Generation, source, before[sibling].Generation)
		}
		if want := member + " joined the tree of " + liveTree + " from " + from; !slices.Contains(joinedNotices(t, pool, member), want) {
			t.Fatalf("the placement notices of %s = %q, want %q", member, joinedNotices(t, pool, member), want)
		}
	}

	for _, tc := range []struct {
		name, from string
		live       bool
	}{
		{name: "a live tree", from: "the tree of " + source, live: true},
		{name: "a closed tree", from: "the closed tree of " + source},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 2)
			before := seed(t, pool, tc.live)
			observeParent(t, pool, admission, member, liveTree)
			moved(t, pool, before, tc.from)
			for _, key := range []string{member, child, grandchild} {
				if got, was := issue(t, pool, key), before[key]; got.Phase != was.Phase || got.Status != was.Status {
					t.Fatalf("%s after the move = %#v, want it at phase %s in status %s as before", key, got, was.Phase, was.Status)
				}
			}
		})
	}

	t.Run("a run of the grandchild open in the live tree holds the move until it closes", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		seed(t, pool, true)
		working := treeMember(grandchild, source, child, "E3", 2)
		working.Phase, working.Status, working.DispatchStatus = phase.Implementing, "in_progress", "in_progress"
		putIssue(t, pool, working)
		seedOwnersPlan(t, pool, grandchild, source, 2, record.PlanTask{State: record.TaskRunning})
		if open := openRuns(t, pool, grandchild); len(open) != 1 {
			t.Fatalf("%s at implementing has %d runs open, want its implementer's one: the premise of this case", grandchild, len(open))
		}
		before := snapshot(t, pool, member, child, grandchild, sibling)

		observeParent(t, pool, admission, member, liveTree)
		for _, key := range []string{member, child, grandchild} {
			if got := issue(t, pool, key); got.Tree != source {
				t.Fatalf("%s stands in the tree of %s while a run of %s is open in %s, want it there", key, got.Tree, grandchild, source)
			}
		}
		if rows := joinedNotices(t, pool, member); len(rows) != 0 {
			t.Fatalf("%s got a placement notice without moving: %v", member, rows)
		}

		applyFact(t, pool, admission, "stop", intake.TaskStopped{Issue: grandchild, Task: "a", By: architectClaim(t, source), Generation: 2})
		moved(t, pool, before, "the tree of "+source)
	})
}

// A member whose own link never moved moves at no event of its own and at no listing: its Dispatch
// parent stands in a live tree, as the parent of a member left beneath one its parked tree gave up
// does, but nothing of the member's own moved it there. The control is the same member whose own
// link moves there, which moves.
func TestAMemberWhoseOwnLinkNeverMovedStaysAtItsOwnEventAndAtAListing(t *testing.T) {
	t.Parallel()
	const source, member = "LEGION-600", "LEGION-601"
	// seed records a parked tree past its linger with member under parent, beside the live tree that
	// takes members, and answers member's record.
	seed := func(t *testing.T, pool *pgxpool.Pool, parent string) record.Issue {
		t.Helper()
		seedClosedTreeAndItsTaker(t, pool)
		root := closedRoot(source, 2)
		root.Status, root.DispatchStatus = "backlog", "backlog"
		putIssue(t, pool, root)
		putIssue(t, pool, treeMember(member, source, parent, "E1", 1))
		return issue(t, pool, member)
	}
	// event is member's own event at seq, as its record shows it, under liveTreeChild.
	event := func(stored record.Issue, seq int64) intake.DispatchIssue {
		return intake.DispatchIssue{Key: member, Seq: seq, Parent: liveTreeChild, Status: stored.DispatchStatus, Title: stored.Title,
			Rank: stored.Rank, HandedOver: stored.HandedOver, ResolvedRepo: stored.Repo}
	}
	for _, tc := range []struct {
		name  string
		moves bool
		take  func(t *testing.T, pool *pgxpool.Pool, admission *Admission, stored record.Issue)
	}{
		{name: "a title edit of its own", take: func(t *testing.T, pool *pgxpool.Pool, admission *Admission, stored record.Issue) {
			edit := event(stored, 2)
			edit.Type, edit.Title, edit.PersonActor = "issue.updated", "renamed", "operator"
			apply(t, pool, admission, "title-"+member, edit, admission.engine)
		}},
		{name: "a listing", take: func(t *testing.T, pool *pgxpool.Pool, admission *Admission, stored record.Issue) {
			reconcileListed(t, pool, admission, 2, event(stored, 2))
		}},
		{name: "control: its own link moved there", moves: true, take: func(t *testing.T, pool *pgxpool.Pool, admission *Admission, stored record.Issue) {
			observeParent(t, pool, admission, member, liveTreeChild)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 2)
			parent := liveTreeChild
			if tc.moves {
				parent = source
			}
			stored := seed(t, pool, parent)
			tc.take(t, pool, admission, stored)
			want := source
			if tc.moves {
				want = liveTree
			}
			if got := issue(t, pool, member); got.Tree != want || got.Generation != stored.Generation {
				t.Fatalf("%s stands in the tree of %s at generation %d, want the tree of %s at generation %d", member, got.Tree, got.Generation, want, stored.Generation)
			}
		})
	}
}

// issueReads is a record.Store that counts each read of an issue's record, by key: Issue's, and
// IssuesByKey's of each key it asks for.
type issueReads struct {
	record.Store
	mu    sync.Mutex
	reads map[string]int
}

func (s *issueReads) count(keys ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, key := range keys {
		s.reads[key]++
	}
}

func (s *issueReads) of(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads[key]
}

func (s *issueReads) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	s.count(key)
	return s.Store.Issue(ctx, tx, key)
}

func (s *issueReads) IssuesByKey(ctx context.Context, tx pgx.Tx, keys []string) ([]record.Issue, error) {
	s.count(keys...)
	return s.Store.IssuesByKey(ctx, tx, keys)
}

// A pass reads the record of no member that owes no move, though the member's recorded parent
// stands in another tree: the owed moves are read from their marks (workflow's memberMoveOwed), not
// from the members. The control is the same member with its move owed, which the pass reads.
func TestAPassReadsNoMemberThatOwesNoMove(t *testing.T) {
	t.Parallel()
	const source, member = "LEGION-600", "LEGION-601"
	for _, tc := range []struct {
		name string
		owed bool
	}{
		{name: "no move owed"},
		{name: "control: its move owed", owed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			log := slog.New(slog.NewTextHandler(io.Discard, nil))
			reads := &issueReads{Store: record.NewStore(), reads: map[string]int{}}
			engine := workflow.New(reads, workflow.Config{Project: testProject, Repositories: testRepositories,
				Clock: func() time.Time { return fixedNow }}, log, workflowtest.Core)
			admission := New(record.NewStore(), engine, 2, testProject, log)
			admission.now = func() time.Time { return fixedNow }
			seedClosedTreeAndItsTaker(t, pool)
			root := closedRoot(source, 2)
			root.Status, root.DispatchStatus = "backlog", "backlog"
			root.LingerUntil = new(fixedNow.Add(time.Hour))
			putIssue(t, pool, root)
			putIssue(t, pool, treeMember(member, source, liveTreeChild, "E1", 1))
			if tc.owed {
				stored := issue(t, pool, member)
				inTx(t, pool, func(tx pgx.Tx) {
					id := fmt.Sprintf("%s:%s:%d", member, liveTreeChild, stored.DesignNewsPlacement)
					if _, err := record.NewStore().MarkProcessed(context.Background(), tx, "member-move-owed", id); err != nil {
						t.Fatalf("mark the move of %s owed: %v", member, err)
					}
				})
			}

			applyFact(t, pool, admission, "tick", intake.ControllerTick{})

			if got := reads.of(member); tc.owed != (got > 0) {
				t.Fatalf("the pass read %s's record %d times, want reads %t: only a member that owes a move is read", member, got, tc.owed)
			}
		})
	}
}
