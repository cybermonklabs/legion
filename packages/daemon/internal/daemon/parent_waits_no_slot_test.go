package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestParentWaitsKeepsItsSlotAndComesBack(t *testing.T) {
	t.Parallel()
	parent := startedParent
	filed := dispatch.IssueSummary{Key: filedChild, Status: "triage", Parent: &parent, LastSeq: 1}

	t.Run("the tick's re-read moves a parent over a child filed in triage, a restart keeps the start it holds, and the child's move to icebox brings it back", func(t *testing.T) {
		ctx := context.Background()
		pool := isolatedOutboxPool(t)
		client := &tickDispatch{summaries: []dispatch.IssueSummary{filed}}
		w := tickRuntime(t, pool, client)
		seedStartedParent(t, pool, startedParent)

		w.applyControllerTick(ctx, time.Now())

		if asked, listings := client.asked(), client.listings(); len(asked) != 0 || listings != 1 {
			t.Fatalf("the first turn read %v singly and listed the project %d times, want no single read and one listing for the children", asked, listings)
		}
		if row := tickMirrored(t, pool)[filedChild]; row.Status != "triage" || row.Parent != startedParent {
			t.Fatalf("the mirror holds %s as %+v after one turn, want the listing's reading: triage under %s", filedChild, row, startedParent)
		}
		moved := recordOf(t, pool, record.NewStore(), startedParent)
		if moved.Phase != phase.AwaitingChildren || moved.ChildrenWait == nil || moved.ChildrenWait.Start != phase.Implementing {
			t.Fatalf("%s after the turn = phase %s, held start %+v; want awaiting_children holding implementing", startedParent, moved.Phase, moved.ChildrenWait)
		}
		slots, err := store.ReadOnly(ctx, pool, "read the admission slots", func(ctx context.Context, tx pgx.Tx) ([]record.Slot, error) {
			return record.NewStore().Slots(ctx, tx)
		})
		if err != nil {
			t.Fatalf("read the admission slots: %v", err)
		}
		if at := slices.IndexFunc(slots, func(slot record.Slot) bool { return slot.Issue == startedParent }); at < 0 || slots[at].WaitsSince == nil {
			t.Fatalf("slots = %+v, want %s to keep its slot, marked as waiting on its child", slots, startedParent)
		}

		restartedStore, err := testpg.OpenStore(ctx, pool.Config().ConnString())
		if err != nil {
			t.Fatalf("open a new store on the database: %v", err)
		}
		t.Cleanup(restartedStore.Close)
		restarted := tickRuntime(t, restartedStore.Pool(), client)

		restarted.applyControllerTick(ctx, time.Now().Add(time.Second))

		if asked, listings := client.asked(), client.listings(); len(asked) != 0 || listings != 2 {
			t.Fatalf("the turns read %v singly and listed the project %d times, want the second turn to take its child from one listing as well", asked, listings)
		}
		again := recordOf(t, pool, record.NewStore(), startedParent)
		if again.Phase != phase.AwaitingChildren || !sameChildrenWait(again.ChildrenWait, moved.ChildrenWait) {
			t.Fatalf("%s after the restarted daemon's turn = phase %s, held start %+v; want it waiting still with %+v",
				startedParent, again.Phase, again.ChildrenWait, moved.ChildrenWait)
		}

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
		if !implementerStartHolds(task, moved.ChildrenWait.Task, claim.IssueBranch(startedParent)) {
			t.Fatalf("the implementer's start carries %q, want the task it held, %q, with the implementer's branch preparation", task, moved.ChildrenWait.Task)
		}
	})

	t.Run("a release of the waiting parent's pod arms no backstop", func(t *testing.T) {
		ctx := context.Background()
		pool := isolatedOutboxPool(t)
		client := &tickDispatch{summaries: []dispatch.IssueSummary{filed}}
		w := tickRuntime(t, pool, client)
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

		w.applyControllerTick(ctx, time.Now())
		waiting := recordOf(t, pool, record.NewStore(), startedParent)
		if waiting.Phase != phase.AwaitingChildren {
			t.Fatalf("%s after the turn = %s, want awaiting_children", startedParent, waiting.Phase)
		}

		if err := runner.armBackstops(ctx, waiting); err != nil {
			t.Fatalf("arm the release's backstops: %v", err)
		}
		if open := armed(); open != 0 {
			t.Fatalf("open backstops after the release in awaiting_children = %d, want none", open)
		}
	})
}

func sameChildrenWait(a, b *record.ChildrenWait) bool {
	return a != nil && b != nil && a.Start == b.Start && a.Task == b.Task && a.Reason == b.Reason && a.Since.Equal(b.Since)
}
