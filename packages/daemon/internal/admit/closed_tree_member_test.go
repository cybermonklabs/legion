package admit

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const liveTree, closedTree = "LEGION-168", "LEGION-500"

const closedTreeRepo, closedTreeBranch = "acme/tools", "release/v7.1"

// Expiry does not clear the deadline; a later generation does.
func closedRoot(key string, generation uint64) record.Issue {
	ran := fixedNow.Add(-time.Hour)
	return record.Issue{Key: key, Repo: closedTreeRepo, DefaultBranch: closedTreeBranch, GitHubRepo: closedTreeRepo,
		Project: testProject, Title: key, Tree: key, Phase: phase.Done, Generation: generation, LingerUntil: &ran,
		Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "C", HandedOver: true, LastDispatchSeq: 1}
}

func treeMember(key, tree, parent, rank string, generation uint64) record.Issue {
	return record.Issue{Key: key, Repo: closedTreeRepo, DefaultBranch: closedTreeBranch, GitHubRepo: closedTreeRepo,
		Project: testProject, Title: key, Tree: tree, Parent: record.ParentOf(parent), Phase: phase.Admitted,
		Generation: generation, Status: "todo", DispatchStatus: "todo", Rank: rank, HandedOver: true, LastDispatchSeq: 1}
}

func snapshot(t *testing.T, pool *pgxpool.Pool, keys ...string) map[string]record.Issue {
	t.Helper()
	got := make(map[string]record.Issue, len(keys))
	for _, key := range keys {
		got[key] = issue(t, pool, key)
	}
	return got
}

// Check the held reason that state serves, not a diagnostic from the admission pass.
func heldRowsOf(t *testing.T, pool *pgxpool.Pool, admission *Admission) map[string]record.HeldIssue {
	t.Helper()
	rows := map[string]record.HeldIssue{}
	inTx(t, pool, func(tx pgx.Tx) {
		state, err := projection.Project(context.Background(), projection.Inputs{
			Tx: tx, Store: record.NewStore(), Project: testProject,
			Steps: admission.engine.GatedSteps(), Now: fixedNow,
		})
		if err != nil {
			t.Fatalf("project the state: %v", err)
		}
		for _, row := range state.Admission.Held {
			rows[row.Issue] = row
		}
	})
	return rows
}

func heldReasons(t *testing.T, pool *pgxpool.Pool, admission *Admission) map[string]record.HeldReason {
	t.Helper()
	rows := heldRowsOf(t, pool, admission)
	reasons := make(map[string]record.HeldReason, len(rows))
	for issue, row := range rows {
		reasons[issue] = row.Reason
	}
	return reasons
}

func assertHeld(t *testing.T, pool *pgxpool.Pool, admission *Admission, want record.HeldReason, keys ...string) {
	t.Helper()
	held := heldReasons(t, pool, admission)
	for _, key := range keys {
		if got := held[key]; got != want {
			t.Fatalf("admission.held holds %s for %q, want %q: %#v", key, got, want, held)
		}
	}
}

func handoverRows(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(context.Background(), `select count(*) from handovers`).Scan(&rows); err != nil {
		t.Fatalf("count hand-over fences: %v", err)
	}
	return rows
}

func dispatchWrites(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	return len(payloadsOf[record.StatusWrite](effects(t, pool)))
}

func TestAdmissionLeavesClosedTreeMembersHeld(t *testing.T) {
	t.Parallel()
	t.Run("after the linger expired", func(t *testing.T) {
		const plain, blocked, deep, blocker = "LEGION-501", "LEGION-502", "LEGION-503", "LEGION-900"
		pool := migratedPool(t)
		admission := quiet(t, 1)
		seedOpenTree(t, pool, liveTree)
		putIssue(t, pool, closedRoot(closedTree, 4))
		putIssue(t, pool, treeMember(plain, closedTree, closedTree, "B", 2))
		putIssue(t, pool, treeMember(blocked, closedTree, closedTree, "C", 3))
		putIssue(t, pool, treeMember(deep, closedTree, closedTree, "D", 5))
		seedMirror(t, pool, blocked, "todo", blocker)
		seedMirror(t, pool, blocker, "in_progress")
		// A repeated pass must not duplicate or consume the existing hand-over.
		inTx(t, pool, func(tx pgx.Tx) {
			if err := record.NewStore().PutHandover(context.Background(), tx, record.Handover{Issue: plain, Tree: closedTree, Generation: 4}); err != nil {
				t.Fatalf("seed the hand-over fence: %v", err)
			}
		})
		members := []string{plain, blocked, deep}
		before := snapshot(t, pool, members...)

		for _, id := range []string{"tick-1", "tick-2"} {
			applyFact(t, pool, admission, id, intake.ControllerTick{})
			if got := snapshot(t, pool, members...); !reflect.DeepEqual(got, before) {
				t.Fatalf("the records after %s = %#v; want them unchanged at %#v", id, got, before)
			}
			if rows := handoverRows(t, pool); rows != 1 {
				t.Fatalf("hand-over fences after %s = %d, want the one the closed tree's linger left", id, rows)
			}
			if writes := dispatchWrites(t, pool); writes != 0 {
				t.Fatalf("Dispatch writes after %s = %d, want none: the daemon starts no issue of a closed tree", id, writes)
			}
			assertHeld(t, pool, admission, record.HeldTreeClosed, members...)
			assertWaiting(t, pool, nil)
		}

		assertSlots(t, pool, []record.Slot{{Issue: liveTree, Index: 0, AdmittedAt: fixedNow}})
	})

	for _, status := range []string{record.DoneStatus, "backlog"} {
		t.Run("during linger at "+status, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 2)
			seedOpenTree(t, pool, liveTree)
			const member = "LEGION-601"
			root := closedRoot(closedTree, 2)
			until := fixedNow.Add(time.Hour)
			root.Status, root.DispatchStatus, root.LingerUntil = status, status, &until
			putIssue(t, pool, root)
			putIssue(t, pool, treeMember(member, closedTree, closedTree, "E", 1))
			before := issue(t, pool, member)

			applyFact(t, pool, admission, "tick", intake.ControllerTick{})

			if got := issue(t, pool, member); !reflect.DeepEqual(got, before) {
				t.Fatalf("member after the pass = %#v; want unchanged record %#v", got, before)
			}
			assertHeld(t, pool, admission, record.HeldTreeClosed, member)
			assertWaiting(t, pool, nil)
			assertSlots(t, pool, []record.Slot{{Issue: liveTree, Index: 0, AdmittedAt: fixedNow}})
		})
	}
}

func TestAdmissionLeavesAParkedTreeAndItsMembersUnchanged(t *testing.T) {
	t.Parallel()
	const parkedTree, member, child, grandchild, sibling = "LEGION-700", "LEGION-701", "LEGION-702", "LEGION-703", "LEGION-704"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedOpenTree(t, pool, liveTree)
	root := closedRoot(parkedTree, 3)
	root.Status, root.DispatchStatus = "backlog", "backlog"
	putIssue(t, pool, root)
	// The member ran: it was implementing at the generation its root was parked at.
	working := treeMember(member, parkedTree, parkedTree, "F", 4)
	working.Phase, working.Status, working.DispatchStatus = phase.Implementing, "in_progress", "in_progress"
	putIssue(t, pool, working)
	finished := treeMember(child, parkedTree, member, "F1", 2)
	finished.Phase, finished.Status, finished.DispatchStatus = phase.Done, "backlog", "backlog"
	putIssue(t, pool, finished)
	putIssue(t, pool, treeMember(grandchild, parkedTree, child, "F2", 1))
	putIssue(t, pool, treeMember(sibling, parkedTree, parkedTree, "G", 1))
	keys := []string{member, child, grandchild, sibling}
	before := snapshot(t, pool, keys...)

	for _, id := range []string{"tick-1", "tick-2"} {
		applyFact(t, pool, admission, id, intake.ControllerTick{})
		if got := snapshot(t, pool, keys...); !reflect.DeepEqual(got, before) {
			t.Fatalf("the records after %s = %#v; want them unchanged at %#v", id, got, before)
		}
		assertHeld(t, pool, admission, record.HeldTreeParked, member, grandchild, sibling)
	}

	if writes := dispatchWrites(t, pool); writes != 0 {
		t.Fatalf("Dispatch writes = %d; want none for a parked tree", writes)
	}
	assertWaiting(t, pool, nil)
	assertSlots(t, pool, []record.Slot{{Issue: liveTree, Index: 0, AdmittedAt: fixedNow}})
}
