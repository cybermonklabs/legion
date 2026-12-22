package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// The daemon's side of a parent waiting on its open Dispatch children (dispatch://INFRA-3320 R11,
// R12, R13, and its check dispatch://INFRA-3320/artifact/verification-md#b-k13): the controller
// tick's re-read, which is the only read that reaches a child filed and not released, and the
// restart between the move and the return.
func TestParentWaitsHoldsNoSlotAndComesBack(t *testing.T) {
	t.Parallel()
	parent := startedParent
	filed := dispatch.IssueSummary{Key: filedChild, Status: "triage", Parent: &parent, LastSeq: 1}

	// The project waits on 25 keys or fewer: one root fewer than the single-read bound each waits
	// on a blocker of its own, and the waiting parent's open child, once the mirror holds it, is
	// the bound's last key. Every one of them is a key of this project, so each turn takes them
	// from the one listing it makes for the children of the issues whose phases started, and reads
	// none of them singly: the listing holds every key of the project with the fields a single read
	// gives. The first turn takes the filed child from that listing, though it sends the daemon no
	// event, and its own admission pass moves the parent. A daemon restart before the next turn, on
	// a new store with a new engine and a new admission, finds the parent waiting with the start it
	// held; the child then moves to icebox, with no event either, and one more turn takes the
	// parent back to that start.
	t.Run("the tick's re-read moves a parent over a child filed in triage, a restart keeps the start it holds, and the child's move to icebox brings it back", func(t *testing.T) {
		ctx := context.Background()
		pool := isolatedOutboxPool(t)
		client := &tickDispatch{summaries: []dispatch.IssueSummary{filed}}
		w := tickRuntime(t, pool, client)
		seedStartedParent(t, pool, startedParent)
		seedBlockedRoots(t, pool, blockers.ReadFanout-1)

		w.applyControllerTick(ctx, time.Now())

		if asked, listings := client.asked(), client.listings(); len(asked) != 0 || listings != 1 {
			t.Fatalf("the first turn read %v singly and listed the project %d times, want no single read and one listing for the %d blockers and the children",
				asked, listings, blockers.ReadFanout-1)
		}
		if row := tickMirrored(t, pool)[filedChild]; row.Status != "triage" || row.Parent != startedParent {
			t.Fatalf("the mirror holds %s as %+v after one turn, want the listing's reading: triage under %s", filedChild, row, startedParent)
		}
		moved := recordOf(t, pool, record.NewStore(), startedParent)
		if moved.Phase != phase.AwaitingChildren || moved.ChildrenWait == nil || moved.ChildrenWait.Start != phase.Implementing {
			t.Fatalf("%s after the turn = phase %s, held start %+v; want awaiting_children holding implementing", startedParent, moved.Phase, moved.ChildrenWait)
		}
		if slotted := tickSlotted(t, pool); slices.Contains(slotted, startedParent) {
			t.Fatalf("slots = %v, want none for the waiting parent", slotted)
		}

		// The restart.
		restartedStore, err := testpg.OpenStore(ctx, pool.Config().ConnString())
		if err != nil {
			t.Fatalf("open a new store on the database: %v", err)
		}
		t.Cleanup(restartedStore.Close)
		restarted := tickRuntime(t, restartedStore.Pool(), client)

		restarted.applyControllerTick(ctx, time.Now().Add(time.Second))

		if asked, listings := client.asked(), client.listings(); len(asked) != 0 || listings != 2 {
			t.Fatalf("the turns read %v singly and listed the project %d times, want the second turn to take the %d keys of the bound from one listing as well",
				asked, listings, blockers.ReadFanout)
		}
		again := recordOf(t, pool, record.NewStore(), startedParent)
		if again.Phase != phase.AwaitingChildren || !sameChildrenWait(again.ChildrenWait, moved.ChildrenWait) {
			t.Fatalf("%s after the restarted daemon's turn = phase %s, held start %+v; want it waiting still with %+v",
				startedParent, again.Phase, again.ChildrenWait, moved.ChildrenWait)
		}

		// The child moves to icebox, with no event.
		iceboxed := filed
		iceboxed.Status, iceboxed.LastSeq = "icebox", 2
		client.summaries = []dispatch.IssueSummary{iceboxed}

		restarted.applyControllerTick(ctx, time.Now().Add(2*time.Second))

		if row := tickMirrored(t, pool)[filedChild]; row.Status != "icebox" || row.Seq != 2 {
			t.Fatalf("the mirror holds %s as %+v, want icebox at 2", filedChild, row)
		}
		back := recordOf(t, pool, record.NewStore(), startedParent)
		if back.Phase != phase.Implementing || back.ChildrenWait != nil {
			t.Fatalf("%s after its only child moved to icebox and one more turn = phase %s, held start %+v; want implementing, the start it held",
				startedParent, back.Phase, back.ChildrenWait)
		}
		var task string
		if err := pool.QueryRow(ctx, `select coalesce(payload->>'task', '') from outbox where issue = $1 and kind = 'supervise'
			and payload->>'op' = 'start' and payload->>'role' = $2 order by id desc limit 1`, startedParent, string(claim.RoleImplementer)).Scan(&task); err != nil {
			t.Fatalf("read the implementer's start of %s: %v", startedParent, err)
		}
		// With no child merged, the return gives exactly the task it held: it asks for no forward
		// merge (dispatch://INFRA-3320 R12) and names no child as merged, the one child having
		// moved to icebox.
		if task != moved.ChildrenWait.Task {
			t.Fatalf("the implementer's start carries %q, want the task it held, %q", task, moved.ChildrenWait.Task)
		}
	})
}

// sameChildrenWait says whether a and b are one held start, its moment compared as an instant.
func sameChildrenWait(a, b *record.ChildrenWait) bool {
	return a != nil && b != nil && a.Start == b.Start && a.Task == b.Task && a.Reason == b.Reason && a.Since.Equal(b.Since)
}
