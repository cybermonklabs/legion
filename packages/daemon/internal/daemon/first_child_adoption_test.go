package daemon

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAFirstChildRecordingAdoptsAQueuedRootWhoseAncestryHasNotChanged(t *testing.T) {
	t.Parallel()
	const tree, child, root = "LEGION-168", "LEGION-169", "LEGION-214"
	ctx := context.Background()
	queued := recordedOn(root, root, "todo")
	queued.Phase, queued.DispatchStatus, queued.Rank, queued.LastDispatchSeq = phase.Admitted, "todo", "B", 1
	queued.Parent, queued.Ancestry = record.ParentOf(child), []string{child, tree}
	line := newAncestryLine(t, tree, queued)
	w := line.w
	w.engine, w.admission = line.engine, line.admit
	w.handlers = []intake.Handler{w.engine, w.admission}
	line.client.issues[child] = shownUnder(child, "backlog", tree, true)
	line.client.issues[root] = observedUnder(root, "todo", child, 1, true)

	event := intake.DispatchIssue{Key: child, Seq: 1, Type: "issue.updated", Status: "backlog", Title: child,
		Parent: tree, Rank: "B", HandedOver: true, ResolvedRepo: "acme/widgets"}
	before, err := w.prepareRepository(ctx, event)
	if err != nil {
		t.Fatalf("prepare the backlog event: %v", err)
	}
	if result, err := intake.ApplyFact(ctx, w.pool, "dispatch", "first-child-backlog", before, w.handlers...); err != nil || result.Refusal != nil {
		t.Fatalf("apply the backlog event = %#v, %v", result, err)
	}
	if got := readIssue(t, w.pool, child); got != nil {
		t.Fatalf("backlog event recorded %s = %#v, want it still unrecorded", child, got)
	}
	if got := readIssue(t, w.pool, root); got == nil || got.Tree != root || !slices.Equal(got.Ancestry, []string{child, tree}) {
		t.Fatalf("after the backlog event %s = %#v, want it still queued with ancestry [%s %s]", root, got, child, tree)
	}

	event.Seq, event.Status = 2, "todo"
	shown := shownUnder(child, "todo", tree, true)
	shown.LastSeq = event.Seq
	line.client.issues[child] = shown
	prepared, err := w.prepareRepository(ctx, event)
	if err != nil {
		t.Fatalf("prepare the first todo event: %v", err)
	}
	if prepared.Parent != tree || !slices.Equal(prepared.Ancestry, []string{tree}) {
		t.Fatalf("todo preparation = %#v, want the same parent and ancestry", prepared)
	}
	if result, err := intake.ApplyFact(ctx, w.pool, "dispatch", "first-child-todo", prepared, w.handlers...); err != nil || result.Refusal != nil {
		t.Fatalf("apply the first todo event = %#v, %v", result, err)
	}
	if got := readIssue(t, w.pool, child); got == nil || got.Tree != tree || intake.ParentKey(got.Parent) != tree || got.LastDispatchSeq != event.Seq {
		t.Fatalf("after its first todo event %s = %#v, want it recorded under %s at sequence %d", child, got, tree, event.Seq)
	}
	adopted := readIssue(t, w.pool, root)
	if adopted == nil || adopted.Tree != tree {
		t.Fatalf("after %s's todo event %s = %#v, want it adopted into %s by that event's own transaction", child, root, adopted, tree)
	}
	if _, _, last := w.admission.OwedPasses(); last.Began.IsZero() || last.Owed || last.Fact != "intake.DispatchIssue" {
		t.Fatalf("last admission pass = %+v, want the first child's own Dispatch issue pass", last)
	}

	removed := workflow.RecordedFact(*adopted)
	removed.Seq, removed.Type, removed.Parent = 3, "issue.updated", ""
	prepared, err = w.prepareRepository(ctx, removed)
	if err != nil {
		t.Fatalf("prepare the queued root's parent removal: %v", err)
	}
	if result, err := intake.ApplyFact(ctx, w.pool, "dispatch", "first-child-parent-removed", prepared, w.handlers...); err != nil || result.Refusal != nil {
		t.Fatalf("apply the queued root's parent removal = %#v, %v", result, err)
	}
	if got := readIssue(t, w.pool, root); got == nil || got.Tree != tree || got.Parent != nil || got.LastDispatchSeq != removed.Seq {
		t.Fatalf("after its parent was removed %s = %#v, want it still in %s with no parent at sequence %d", root, got, tree, removed.Seq)
	}
}

func TestAFirstChildRecordingCannotAdoptAQueuedRootThatMovedAway(t *testing.T) {
	t.Parallel()
	const tree, former, current, root = "LEGION-168", "LEGION-169", "LEGION-170", "LEGION-214"
	queued := recordedOn(root, root, "todo")
	queued.Phase, queued.DispatchStatus, queued.Rank, queued.LastDispatchSeq = phase.Admitted, "todo", "B", 2
	queued.Parent, queued.Ancestry = record.ParentOf(former), []string{former, tree}
	line := newAncestryLine(t, tree, queued)
	line.client.issues[former] = observedUnder(former, "todo", tree, 4, true)
	line.client.issues[current] = observedUnder(current, "backlog", tree, 3, false)
	line.client.issues[root] = observedUnder(root, "todo", current, 5, true)

	line.deliver(intake.DispatchIssue{Key: former, Seq: 4, Type: "issue.updated", Status: "todo", Title: former,
		Parent: tree, Rank: "B", HandedOver: true, ResolvedRepo: "acme/widgets"})
	if got := readIssue(t, line.pool, former); got == nil || got.Tree != tree {
		t.Fatalf("first recording of %s = %+v, want it in %s", former, got, tree)
	}
	if got := readIssue(t, line.pool, root); got == nil || got.Tree != root || got.Generation != queued.Generation ||
		intake.ParentKey(got.Parent) != current || !slices.Equal(got.Ancestry, []string{current, tree}) || got.LastDispatchSeq != 2 {
		t.Fatalf("after first recording of the former parent %s = %+v, want current parent %s, no adoption, and lifecycle sequence 2", root, got, current)
	}

	line.client.issues[current] = observedUnder(current, "todo", tree, 6, true)
	event := intake.DispatchIssue{Key: current, Seq: 6, Type: "issue.updated", Status: "todo", Title: current,
		Parent: tree, Rank: "B", HandedOver: true, ResolvedRepo: "acme/widgets"}
	line.deliver(event)
	line.deliver(event)
	if got := readIssue(t, line.pool, root); got == nil || got.Tree != tree || got.Generation != queued.Generation+1 || intake.ParentKey(got.Parent) != current {
		t.Fatalf("after recording and replaying the current parent %s = %+v, want one adoption through %s into %s", root, got, current, tree)
	}
}

func TestAQueuedRootCannotJoinItsMovedParentsFormerTree(t *testing.T) {
	t.Parallel()
	const formerTree, moved, currentParent, root = "LEGION-168", "LEGION-169", "LEGION-170", "LEGION-214"
	member := recordedOn(moved, formerTree, "in_progress")
	member.Parent, member.LastDispatchSeq, member.DispatchStatus, member.HandedOver = record.ParentOf(formerTree), 5, "in_progress", false
	queued := recordedOn(root, root, "todo")
	queued.Phase, queued.DispatchStatus, queued.LastDispatchSeq = phase.Admitted, "todo", 2
	queued.Parent, queued.Ancestry = record.ParentOf(moved), []string{moved, formerTree}
	line := newAncestryLine(t, formerTree, member, queued, recordedOn(currentParent, currentParent, "in_progress"))
	holdSlot(t, line.pool, currentParent)
	openTree(t, line.pool, queued.Project, currentParent)
	line.client.issues[moved] = observedUnder(moved, "in_progress", currentParent, 6, false)
	line.client.issues[root] = observedUnder(root, "todo", moved, 2, true)
	line.client.issues[currentParent] = observedUnder(currentParent, "in_progress", "", 4, true)
	w := line.w
	w.engine, w.admission, w.dispatchProject = line.engine, line.admit, queued.Project
	w.handlers = admit.Handlers(line.records, queued.Project, w.engine, w.admission)
	line.admit.UseTaskAdmission(func(context.Context, string) (dispatch.WorkflowSnapshot, error) {
		return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NO_ROUTE"}
	}, nil)
	ctx := line.admit.ReadTaskAdmission(t.Context(), []string{root, formerTree, moved, currentParent})

	fact := workflow.RecordedFact(member)
	fact.Seq, fact.Type, fact.Parent, fact.ParentKnown = 6, "issue.updated", currentParent, true
	prepared, err := w.prepareRepository(ctx, fact)
	if err != nil {
		t.Fatalf("prepare the parent's move: %v", err)
	}
	if result, err := intake.ApplyFact(ctx, line.pool, "dispatch", "move-the-queued-roots-parent", prepared, w.handlers...); err != nil || result.Refusal != nil {
		t.Fatalf("apply the parent's move: %+v, %v", result, err)
	}
	standing := readIssue(t, line.pool, moved)
	if standing == nil || standing.Tree != formerTree || intake.ParentKey(standing.Parent) != currentParent {
		t.Fatalf("the moved parent must retain its original running tree and its current Dispatch parent: %+v", standing)
	}
	requireWaiting := func(stage string) {
		t.Helper()
		slotted, got := line.slotted(root)
		starts := startIntentsFor(t, line, root)
		if slotted || got == nil || got.Tree != root || got.Generation != queued.Generation || starts != 0 {
			t.Fatalf("after %s, the moved parent's former tree adopted or started its queued child: slot=%t, starts=%d, issue=%+v", stage, slotted, starts, got)
		}
		if intake.ParentKey(got.Parent) != moved || !slices.Equal(got.Ancestry, []string{moved, currentParent}) {
			t.Fatalf("after %s, the waiting root still has old Dispatch ancestry: parent=%q, chain=%v", stage, intake.ParentKey(got.Parent), got.Ancestry)
		}
	}
	requireWaiting("the parent's move")
	applyOwed(t, w, "adoption after the parent's move")
	requireWaiting("the owed pass")
}

func TestALateSameRevisionEventCannotUseParentageReadFromItsReplacement(t *testing.T) {
	t.Parallel()
	const tree, former, current, root, neighbor = "LEGION-168", "LEGION-169", "LEGION-170", "LEGION-214", "LEGION-215"
	queued := recordedOn(root, root, "todo")
	queued.Phase, queued.DispatchStatus, queued.LastDispatchSeq = phase.Admitted, "todo", 6
	queued.Parent, queued.Ancestry = record.ParentOf(former), []string{former, tree}
	previous, next := recordedOn(former, tree, "in_progress"), recordedOn(current, tree, "in_progress")
	previous.Parent, next.Parent = record.ParentOf(tree), record.ParentOf(tree)
	line := newAncestryLine(t, tree, queued, previous, next)
	w := line.w
	w.engine, w.dispatchProject = line.engine, queued.Project
	w.admission = admit.New(line.records, w.engine, 3, queued.Project, quietLogger())
	w.handlers = admit.Handlers(line.records, queued.Project, w.engine, w.admission)
	line.client.issues[former] = observedUnder(former, "in_progress", tree, 6, true)
	line.client.issues[current] = observedUnder(current, "in_progress", tree, 6, true)
	line.client.issues[root] = observedUnder(root, "todo", current, 7, true)
	ctx := t.Context()
	read, err := w.readPlacementParents(ctx, queued)
	if err != nil {
		t.Fatal(err)
	}
	event := intake.DispatchIssue{Key: root, Seq: 6, Type: "issue.updated", Title: root, Parent: former, ParentKnown: true,
		Status: "todo", HandedOver: true, AncestryReads: read.Parents, Ancestry: read.Chain, AncestryComplete: read.Complete}
	if _, err := intake.ApplyFact(ctx, line.pool, "dispatch", "late-same-revision", event, w.handlers...); err != nil {
		t.Fatal(err)
	}
	if got := readIssue(t, line.pool, root); got == nil || got.Tree != root || got.Generation != 1 || startIntentsFor(t, line, root) != 0 {
		t.Fatalf("the certificate alone gave the late event a start: %+v", got)
	}
	if _, _, pass := w.admission.OwedPasses(); !pass.Began.IsZero() {
		t.Fatalf("the certificate alone made the late event settle the trees: %+v", pass)
	}

	waiting := recordedOn(neighbor, neighbor, "todo")
	waiting.Phase, waiting.DispatchStatus, waiting.LastDispatchSeq = phase.Admitted, "todo", 4
	waiting.Parent, waiting.Ancestry = record.ParentOf(root), []string{root, former, tree}
	putOutboxIssue(t, line.pool, line.records, waiting)
	line.client.issues[neighbor] = observedUnder(neighbor, "todo", current, 8, true)
	event.Seq = 5
	event.Reread = w.readQueuedRootParents(ctx, make(ancestry), []record.Issue{waiting})
	if result, err := intake.ApplyFact(ctx, line.pool, "dispatch", "older-event-with-affected-root", event, w.handlers...); err != nil || result.Refusal != nil {
		t.Fatalf("apply the older event with a queued descendant read: %+v, %v", result, err)
	}
	if got := readIssue(t, line.pool, neighbor); got == nil || got.Tree != tree || got.Generation != 2 || intake.ParentKey(got.Parent) != current {
		t.Fatalf("the same settlement did not adopt the other root through its current parent: %+v", got)
	}
	if got := readIssue(t, line.pool, root); got == nil || got.Tree != root || got.Generation != 1 ||
		intake.ParentKey(got.Parent) != former || startIntentsFor(t, line, root) != 0 {
		t.Fatalf("settlement used the replacement's read to adopt or start the root under its former parent: %+v", got)
	}

	applyOwed(t, w, "read the replacement parent")
	if got := readIssue(t, line.pool, root); got == nil || got.Tree != tree || got.Generation != 2 ||
		intake.ParentKey(got.Parent) != current || startIntentsFor(t, line, root) != 1 {
		t.Fatalf("the owed read did not adopt once through %s: %+v", current, got)
	}
}

func TestAQueuedRootsUnreadChainPreventsAdoptionUntilItsOwedRead(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name  string
		typed bool
	}{
		{name: "delivered Dispatch fact"},
		{name: "configured admission reconciliation", typed: true},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			const tree, former, current, bridge, root = "LEGION-168", "LEGION-169", "LEGION-170", "LEGION-171", "LEGION-214"
			queued := recordedOn(root, root, "todo")
			queued.Phase, queued.DispatchStatus, queued.Rank, queued.LastDispatchSeq = phase.Admitted, "todo", "B", 2
			queued.Parent, queued.Ancestry = record.ParentOf(former), []string{former, tree}
			line := newAncestryLine(t, tree, queued)
			w := line.w
			w.dispatchProject, w.engine, w.admission = "LEGION", line.engine, line.admit
			w.handlers = admit.Handlers(line.records, w.dispatchProject, w.engine, w.admission)
			line.client.issues[former] = observedUnder(former, "todo", tree, 4, true)
			line.client.issues[current] = observedUnder(current, "backlog", bridge, 3, false)
			line.client.issues[bridge] = observedUnder(bridge, "backlog", tree, 3, false)
			line.client.issues[root] = observedUnder(root, "todo", current, 5, true)
			line.client.failing = bridge
			if path.typed {
				w.taskIssues = &taskIssueQueue{}
				line.admit.UseTaskAdmission(func(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
					issue, err := line.client.IssueRow(ctx, key)
					return dispatch.WorkflowSnapshot{Issue: key, Project: w.dispatchProject, Revision: issue.LastSeq,
						Open: issue.Status != record.DoneStatus, Status: issue.Status, Labeled: issue.HandedOver}, err
				}, nil)
				shown := line.client.issues[former]
				if err := w.reconcileReadTaskAdmission(t.Context(), []dispatch.IssueSummary{summaryOf(shown)},
					map[string]dispatch.Issue{former: shown}, false, nil); err != nil {
					t.Fatalf("reconcile the first recording of %s: %v", former, err)
				}
				applyOwed(t, w, "while the chain cannot be read")
			} else {
				line.applyEvent(intake.DispatchIssue{Key: former, Seq: 4, Type: "issue.updated", Status: "todo", Title: former,
					Parent: tree, Rank: "B", HandedOver: true, ResolvedRepo: "acme/widgets"})
			}
			if got := readIssue(t, line.pool, former); got == nil || got.Tree != tree {
				t.Fatalf("first recording of %s = %+v, want it in %s", former, got, tree)
			}
			if slotted, got := line.slotted(root); slotted || got == nil || got.Tree != root || got.Generation != 1 {
				t.Fatalf("with an unread chain %s has slot=%v issue=%+v, want no slot or adoption", root, slotted, got)
			}
			if owed, paid, _ := w.admission.OwedPasses(); owed <= paid {
				t.Fatalf("with an unread chain %s owes %d passes and paid %d, want a pass still owed", root, owed, paid)
			}

			line.client.failing = ""
			applyOwed(t, w, "after the chain can be read")
			if slotted, got := line.slotted(root); slotted || got == nil || got.Tree != root || got.Generation != 1 ||
				intake.ParentKey(got.Parent) != current || !slices.Equal(got.Ancestry, []string{current, bridge, tree}) || got.LastDispatchSeq != 2 {
				t.Fatalf("without another event %s has slot=%v issue=%+v, want the current chain through %s without adoption or lifecycle advance", root, slotted, got, current)
			}
		})
	}
}

type childRecordingPassReads struct {
	record.Store
	live int
}

func (s *childRecordingPassReads) LiveIssues(ctx context.Context, tx pgx.Tx, project string) ([]record.Issue, error) {
	s.live++
	return s.Store.LiveIssues(ctx, tx, project)
}

func TestARecordedChildsStatusOnlyTodoStillOwesItsPass(t *testing.T) {
	t.Parallel()
	const tree, child = "LEGION-168", "LEGION-169"
	ctx := context.Background()
	existing := recordedOn(child, tree, "in_progress")
	existing.Parent, existing.DispatchStatus, existing.LastDispatchSeq = record.ParentOf(tree), "in_progress", 1
	line := newAncestryLine(t, tree, existing)
	reads := &childRecordingPassReads{Store: line.records}
	w := line.w
	w.engine = line.engine
	w.admission = admit.New(reads, w.engine, 2, "LEGION", w.log)
	w.handlers = []intake.Handler{w.engine, w.admission}
	event := workflow.RecordedFact(existing)
	event.Seq, event.Type, event.Status = 2, "issue.updated", "todo"
	prepared, err := w.prepareRepository(ctx, asTheIssueWorkerReads(t, w.pool, event))
	if err != nil {
		t.Fatalf("prepare the status-only todo event: %v", err)
	}
	if prepared.Parent != tree || len(prepared.Reread) != 0 {
		t.Fatalf("status-only preparation = %#v, want the parent unchanged with no Reread", prepared)
	}

	if result, err := intake.ApplyFact(ctx, w.pool, "dispatch", "recorded-child-status-only", prepared, w.handlers...); err != nil || result.Refusal != nil {
		t.Fatalf("apply the status-only todo event = %#v, %v", result, err)
	}
	if got := readIssue(t, w.pool, child); got == nil || got.Tree != tree || intake.ParentKey(got.Parent) != tree || got.Status != "todo" || got.LastDispatchSeq != event.Seq || got.Generation != existing.Generation+1 {
		t.Fatalf("after the status-only event %s = %#v, want it re-entered at todo in %s with the same parent at sequence %d", child, got, tree, event.Seq)
	}
	if owed, paid, last := w.admission.OwedPasses(); reads.live != 0 || owed != 1 || paid != 0 || !last.Began.IsZero() {
		t.Fatalf("status-only event read the project %d times, owed %d passes and paid %d, last pass = %+v; want no read, one owed and no pass run", reads.live, owed, paid, last)
	}
}
