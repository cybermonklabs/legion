package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// treeMembers is every issue seedFinishingTree records in the tree of finishedRoot.
var treeMembers = []string{finishedRoot, planning, heldTesting, inRetro, awaiting, inAccepting, finished, parked, unstarted}

// A root's done with no production check and no retro to wait for queues its tree's close due at
// once, and the close retires every member's claims and removes every member's workspace.
func TestARootsDoneClosesItsTreeAtOnce(t *testing.T) {
	t.Parallel()
	pool, admission, engine := seedFinishingTree(t)
	apply(t, pool, admission, "root-closed", intake.DispatchIssue{Key: finishedRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed", Status: "done", Title: finishedRoot, Rank: "A", HandedOver: true}, engine)
	if due := treeCloseDue(t, pool, finishedRoot); len(due) != 1 || !due[0].Equal(fixedNow) {
		t.Fatalf("the close of %s's tree is due at %v, want one close due at its done, %s", finishedRoot, due, fixedNow)
	}

	closeRootsTree(t, pool, admission, engine)
	closed, removed := map[string]bool{}, map[string]bool{}
	for _, effect := range effects(t, pool) {
		switch payload := effect.payload.(type) {
		case record.SuperviseRequest:
			if payload.Op == "tree_close" {
				closed[effect.issue] = true
			}
		case record.WorkspaceRemove:
			removed[effect.issue] = true
		}
	}
	for _, key := range treeMembers {
		if !closed[key] || !removed[key] {
			t.Errorf("%s after its tree closed: claims closed %t, workspace removed %t; want both", key, closed[key], removed[key])
		}
	}
}

// A member still in the workflow when its tree closes stays a member of that closed tree: nothing
// sets it todo for Legion and nothing admits it as a root of its own.
func TestAMemberLeftInTheWorkflowStaysInItsClosedTree(t *testing.T) {
	t.Parallel()
	pool, admission, engine := seedFinishingTree(t)
	apply(t, pool, admission, "root-closed", intake.DispatchIssue{Key: finishedRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed", Status: "done", Title: finishedRoot, Rank: "A", HandedOver: true}, engine)
	closeRootsTree(t, pool, admission, engine)
	for _, effect := range effects(t, pool) {
		if write, ok := effect.payload.(record.StatusWrite); ok && effect.issue != finishedRoot && write.Status == "todo" {
			t.Errorf("the close of %s's tree queued %s's status write %+v, want none", finishedRoot, effect.issue, write)
		}
	}
	for _, key := range []string{planning, heldTesting, inRetro, awaiting, inAccepting, unstarted} {
		if got := issue(t, pool, key); got.Tree != finishedRoot || got.Generation != 1 {
			t.Errorf("%s after its tree closed = tree %s at generation %d, want it left in %s's tree at generation 1", key, got.Tree, got.Generation, finishedRoot)
		}
	}
}

// A person's todo with the label on a child Dispatch still shows under its closed parent admits
// nothing: the child is no root, and its tree does not run.
func TestATodoUnderAClosedParentAdmitsNothing(t *testing.T) {
	t.Parallel()
	pool, admission, engine := seedFinishingTree(t)
	apply(t, pool, admission, "root-closed", intake.DispatchIssue{Key: finishedRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed", Status: "done", Title: finishedRoot, Rank: "A", HandedOver: true}, engine)
	apply(t, pool, admission, "finished-todo", intake.DispatchIssue{Key: finished, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated", Status: "todo", Title: finished, Parent: finishedRoot, Rank: "B", HandedOver: true}, engine)
	got := issue(t, pool, finished)
	if got.Tree != finishedRoot || got.Generation != 1 || got.Phase != phase.Done || holdsSlot(t, pool, finished) || architectStarts(t, pool, finished) != 0 {
		t.Fatalf("%s after a person's todo under its closed parent = tree %s, generation %d, %s, slot %t, %d architect starts; want it in %s's tree at generation 1, done, with no slot and no architect",
			finished, got.Tree, got.Generation, got.Phase, holdsSlot(t, pool, finished), architectStarts(t, pool, finished), finishedRoot)
	}
}

// A child Dispatch shows with no parent is a root in Dispatch, so its todo with the label admits it
// as a root of its own, whether the tree it left runs or has closed, and it carries the run it
// started.
func TestAChildDispatchShowsWithNoParentIsAdmittedAsARoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		closed bool
	}{{name: "live tree"}, {name: "closed tree", closed: true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, admission, engine := seedFinishingTree(t)
			if tc.closed {
				apply(t, pool, admission, "root-closed", intake.DispatchIssue{Key: finishedRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed", Status: "done", Title: finishedRoot, Rank: "A", HandedOver: true}, engine)
			}
			apply(t, pool, admission, "planning-unlinked", intake.DispatchIssue{Key: planning, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated", Status: "todo", Title: planning, Rank: "B", HandedOver: true, PersonActor: "a-person"}, engine)
			got := issue(t, pool, planning)
			if got.Tree != planning || got.Generation != 2 || got.Phase != phase.Planning || got.Parent != nil {
				t.Fatalf("the unlinked %s = tree %s at generation %d in %s, parent %v; want a root of its own at generation 2, still in planning, with no parent",
					planning, got.Tree, got.Generation, got.Phase, got.Parent)
			}
		})
	}
}

// A root a person moves to the backlog parks its tree and queues no close, and the root's todo
// takes the tree back at a new generation with its members where they stood.
func TestAParkedRootQueuesNoCloseAndItsTodoReadmitsItsTree(t *testing.T) {
	t.Parallel()
	pool, admission, engine := seedFinishingTree(t)
	apply(t, pool, admission, "root-parked", intake.DispatchIssue{Key: finishedRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "backlog", Title: finishedRoot, Rank: "A", HandedOver: true}, engine)
	if due := treeCloseDue(t, pool, finishedRoot); len(due) != 0 {
		t.Fatalf("the park of %s queued the close of its tree due at %v, want none", finishedRoot, due)
	}
	if got := issue(t, pool, finishedRoot); got.Phase != phase.Done || got.Status != "backlog" {
		t.Fatalf("the parked root = %s, %s; want it done in backlog", got.Phase, got.Status)
	}

	apply(t, pool, admission, "root-todo", intake.DispatchIssue{Key: finishedRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "todo", Title: finishedRoot, Rank: "A", HandedOver: true}, engine)
	if got := issue(t, pool, finishedRoot); got.Generation != 2 || got.Phase != phase.Admitted {
		t.Fatalf("the root after its todo = generation %d in %s, want generation 2 at admitted", got.Generation, got.Phase)
	}
	if got := issue(t, pool, planning); got.Tree != finishedRoot || got.Phase != phase.Planning {
		t.Fatalf("the re-admitted root's child = tree %s in %s, want it in %s's tree, in planning", got.Tree, got.Phase, finishedRoot)
	}
	if due := treeCloseDue(t, pool, finishedRoot); len(due) != 0 {
		t.Fatalf("the re-admitted tree has a close due at %v, want none", due)
	}
}

// treeCloseDue is when each close of key's tree the outbox holds is due, in order.
func treeCloseDue(t *testing.T, pool *pgxpool.Pool, key string) []time.Time {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select next_at from outbox where issue = $1 and kind = $2 order by id`, key, string(record.OutboxKindCloseTree))
	if err != nil {
		t.Fatalf("read the tree closes of %s: %v", key, err)
	}
	due, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil {
		t.Fatalf("read the tree closes of %s: %v", key, err)
	}
	for i := range due {
		due[i] = due[i].UTC()
	}
	return due
}

// closeRootsTree applies the close of finishedRoot's tree at the generation it closed.
func closeRootsTree(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine intake.Handler) {
	t.Helper()
	if _, err := applyRankedFact(t, context.Background(), pool, "outbox", "close-tree", intake.CloseTree{Issue: finishedRoot, Generation: closedRootGeneration}, engine, admission); err != nil {
		t.Fatalf("close the tree of %s: %v", finishedRoot, err)
	}
}
