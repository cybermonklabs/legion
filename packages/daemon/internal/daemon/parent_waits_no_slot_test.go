package daemon

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// A parent's saved default-task wait survives a daemon restart and ends when a controller listing
// shows its child closed. Releasing a quiet pod with that wait arms no worker backstop.
func TestParentWaitsHoldsNoSlotAndComesBack(t *testing.T) {
	t.Parallel()
	parent := startedParent
	filed := dispatch.IssueSummary{Key: filedChild, Status: "triage", Parent: &parent, LastSeq: 1}

	// The project waits on 25 keys or fewer: one root fewer than the single-read bound each waits
	// on a blocker of its own, and the waiting parent's open child, once the mirror holds it, is
	// the bound's last key. Every one of them is a key of this project, so each turn takes them
	// from the one listing it makes for the children of the issues whose phases started, and reads
	// none of them singly: the listing gives the fields a single read would give.
	// The first turn takes the filed child from that listing, though it sends the daemon no
	// event. A restart on a new store, engine and admission keeps the saved wait. The child
	// then moves to icebox without an event, and the next listing returns the saved start.
	t.Run("a listing finds the filed child, a restart keeps the wait, and moving the child to icebox returns the start", func(t *testing.T) {
		ctx := context.Background()
		pool := isolatedOutboxPool(t)
		client := &tickDispatch{summaries: []dispatch.IssueSummary{filed}}
		w := tickRuntime(t, pool, client)
		seedStartedParent(t, pool, startedParent)
		putSavedParentWait(t, pool, startedParent, filedChild, phase.Implementing)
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

	// An earlier release at implementing arms the implementer's backstop. Arming again with
	// a saved wait must clear that backstop and arm none, since the parent has no running step.
	t.Run("a release of the waiting parent's pod arms no backstop", func(t *testing.T) {
		ctx := context.Background()
		pool := isolatedOutboxPool(t)
		seedStartedParent(t, pool, startedParent)
		project, err := claim.ProjectToken("CAPTURE")
		if err != nil {
			t.Fatalf("project token: %v", err)
		}
		token, err := claim.NewToken(project, startedParent, claim.RoleImplementer)
		if err != nil {
			t.Fatalf("claim token: %v", err)
		}
		st := outboxTreeStore(t, pool)
		if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: project, Tree: startedParent, Issue: startedParent,
			Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, ServingGeneration: 1, State: supervise.StateSuspended,
			SuspendedBy: supervise.SuspendedByReleased, Session: "ses-implementer", SessionFile: "/tmp/implementer.jsonl",
			PluginContract: api.DaemonAPIVersion()}); err != nil {
			t.Fatalf("seed the released implementer: %v", err)
		}
		runner := &outbox{pool: pool, records: record.NewStore(), project: project, dispatchProject: "CAPTURE", trees: st,
			log: quietLogger(), backstop: time.Hour, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
		armed := func() int {
			t.Helper()
			var open int
			if err := pool.QueryRow(ctx, `select count(*) from pod_wake_backstops where issue = $1 and not fired`, startedParent).Scan(&open); err != nil {
				t.Fatalf("count the open backstops: %v", err)
			}
			return open
		}

		if err := runner.armBackstops(ctx, recordOf(t, pool, record.NewStore(), startedParent)); err != nil {
			t.Fatalf("arm the earlier release's backstops: %v", err)
		}
		if open := armed(); open != 1 {
			t.Fatalf("open backstops after the release in implementing = %d, want the implementer's one", open)
		}

		putSavedParentWait(t, pool, startedParent, filedChild, phase.Implementing)
		waiting := recordOf(t, pool, record.NewStore(), startedParent)
		if waiting.Phase != phase.AwaitingChildren {
			t.Fatalf("%s stands in %s, want the stored awaiting_children wait", startedParent, waiting.Phase)
		}

		if err := runner.armBackstops(ctx, waiting); err != nil {
			t.Fatalf("arm the release's backstops: %v", err)
		}
		if open := armed(); open != 0 {
			t.Fatalf("open backstops after the release in awaiting_children = %d, want none", open)
		}
	})
}

func putSavedParentWait(t *testing.T, pool *store.Pool, parent, child string, start phase.Phase) {
	t.Helper()
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return seedSavedParentWait(ctx, tx, record.NewStore(), parent, child, start)
	}); err != nil {
		t.Fatalf("seed a saved child wait for %s: %v", parent, err)
	}
}

// seedSavedParentWait represents a default task whose start was saved and not delivered.
func seedSavedParentWait(ctx context.Context, tx pgx.Tx, records record.Store, parent, child string, start phase.Phase) error {
	issue, err := records.Issue(ctx, tx, parent)
	if err != nil {
		return err
	}
	plan, err := records.Plan(ctx, tx, parent, issue.Generation)
	if err != nil {
		return err
	}
	task, ok := plan.TaskOf("default")
	if !ok {
		return fmt.Errorf("%s has no default task to hold", parent)
	}
	runs, err := records.OpenRuns(ctx, tx, []string{parent})
	if err != nil {
		return err
	}
	for _, run := range runs {
		if run.Ref.Task() == task.ID {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
	}
	issue.Status = "in_progress"
	issue.SetChildrenWait(&record.ChildrenWait{Owner: task.ID, Start: start, Task: "Continue " + parent + ".",
		Reason: child + " is open", Since: time.Now().UTC().Truncate(time.Microsecond), Children: []string{child}})
	if err := records.PutStanding(ctx, tx, *issue, record.PhaseCopy{Phase: phase.AwaitingChildren}); err != nil {
		return err
	}
	return records.ReleaseSlot(ctx, tx, parent)
}

// sameChildrenWait says whether a and b are one held start, its moment compared as an instant.
func sameChildrenWait(a, b *record.ChildrenWait) bool {
	return a != nil && b != nil && a.Start == b.Start && a.Task == b.Task && a.Reason == b.Reason && a.Since.Equal(b.Since)
}
