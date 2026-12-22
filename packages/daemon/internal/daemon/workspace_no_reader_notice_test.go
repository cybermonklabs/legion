package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// The two notices of a pod no path can read each write how they ended on the store's record of
// that read, since the outbox deletes a row it finishes and the record is what says who was told.
// The store records the read of LEGION-1's pod pod-a with its two rows, as the workspace check does
// (store.IdleReleaseDecline.NoReader), and each row then runs through its own executor:
//
//   - its_architect_holds_its_role: the architect's row publishes to the architect's role topic and
//     writes delivered, with the moment, on the architect's record alone; the controller's row,
//     while no registered controller holds its role, waits and writes nothing; once the controller
//     holds it live, it publishes and writes delivered on the controller's record alone;
//   - its_architect_will_not_hold_its_role_again: the architect failed and no start of it is
//     queued, so the architect's row ends undelivered and writes that reason, with no moment, and
//     no copy of it goes to the controller, whose own row is the controller's word.
//
// A record of the controller's row on the architect's side, a delivered outcome for a row that
// ended undelivered, or an outcome for a row that waits fails the case.
func TestANoticeOfAPodNoPathCanReadRecordsHowItEndedForEachRecipient(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state supervise.ClaimState
		// absent is whether the architect's role topic has no live holder.
		absent bool
		// architect is the outcome the architect's row writes, and delivered whether it writes the
		// moment of a delivery.
		architect string
		delivered bool
	}{
		{name: "its_architect_holds_its_role", state: supervise.StateWorking, architect: store.NoReaderDelivered, delivered: true},
		{name: "its_architect_will_not_hold_its_role_again", state: supervise.StateFailed, absent: true,
			architect: "not delivered: its architect legion-legion-legion-1-architect will not hold its role again"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, "LEGION-1", tc.state)
			registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
			publisher := &holderPublisher{}
			if tc.absent {
				publisher.setAbsent(architectTopic(t, "LEGION-1"))
			}
			clock := time.Now().UTC().Truncate(time.Microsecond)
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
				supervisor: sup, project: "legion", now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}

			st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
			if err != nil {
				t.Fatalf("open the store: %v", err)
			}
			t.Cleanup(st.Close)
			reason := "The daemon keeps the pod pod-a of LEGION-1. No path of the pod can read its workspace."
			architect := record.Notice{Kind: record.WorkspaceNoReaderNotice, Role: claim.RoleArchitect, Reason: reason}
			controller := record.ControllerNotice{Kind: record.WorkspaceNoReaderNotice, Reason: reason}
			architectRow, controllerRow := mustOutboxRow(t, "LEGION-1", architect, clock), mustOutboxRow(t, "LEGION-1", controller, clock)
			if told, err := st.DeclineLeftPodClose(ctx, "legion", "LEGION-1", store.IdleReleaseDecline{At: clock, Role: claim.RoleArchitect,
				Reason: pods.DeclineWorkspaceNoReader, PodUID: "pod-a", NoReader: &store.WorkspaceNoReader{Operation: store.PodReleaseLeftPodClose,
					Evidence:   []string{"architect: the shim refused workspace-work in a response frame"},
					Architect:  idleReleaseRow(architectRow, false),
					Controller: idleReleaseRow(controllerRow, false)}}); err != nil || !told {
				t.Fatalf("record the read of pod-a = %t, %v; want its two notices queued", told, err)
			}
			observed := func() store.NoReaderObservation {
				t.Helper()
				read, err := st.WorkspaceReleaseRecords(ctx, "legion", "LEGION-1")
				if err != nil || len(read.Observations) != 1 {
					t.Fatalf("the records of LEGION-1 = %+v, %v; want the one observation of pod-a", read, err)
				}
				return read.Observations[0]
			}
			ids := observed()
			architectRow.ID, architectRow.LeaseToken = ids.Architect.OutboxID, leaseOutboxRow(t, pool, ids.Architect.OutboxID)
			controllerRow.ID, controllerRow.LeaseToken = ids.Controller.OutboxID, leaseOutboxRow(t, pool, ids.Controller.OutboxID)

			if err := runner.notice(ctx, architectRow, architect); err != nil {
				t.Fatalf("run the architect's row: %v", err)
			}
			got := observed()
			if !strings.HasPrefix(got.Architect.Outcome, tc.architect) || got.Architect.DeliveredAt.IsZero() == tc.delivered ||
				(tc.delivered && !got.Architect.DeliveredAt.Equal(clock)) {
				t.Fatalf("the architect's record after its row = %+v, want the outcome %q, with a moment of delivery only where it was delivered", got.Architect, tc.architect)
			}
			if got.Controller.Outcome != "" || !got.Controller.DeliveredAt.IsZero() {
				t.Fatalf("the controller's record after the architect's row = %+v, want none: the architect's row writes the architect's record alone", got.Controller)
			}
			var copies int
			if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'controller_notice'
				and payload->>'kind' = 'workspace-no-reader'`).Scan(&copies); err != nil {
				t.Fatalf("count the controller's rows: %v", err)
			}
			if copies != 1 {
				t.Fatalf("the controller's workspace-no-reader rows = %d, want its own one alone: the architect's notice is no disk notice", copies)
			}

			if err := runner.controllerNotice(ctx, controllerRow, controller); err == nil {
				t.Fatal("the controller's row ran while no controller holds its role, want it to wait")
			}
			if got := observed(); got.Controller.Outcome != "" || !got.Controller.Queued {
				t.Fatalf("the controller's record while its row waits = %+v, want no outcome and the row queued", got.Controller)
			}
			publisher.holds(legionController, "ses_controller")
			clock = clock.Add(time.Minute)
			if err := runner.controllerNotice(ctx, controllerRow, controller); err != nil {
				t.Fatalf("run the controller's row once the controller holds its role: %v", err)
			}
			done := observed()
			if done.Controller.Outcome != store.NoReaderDelivered || !done.Controller.DeliveredAt.Equal(clock) {
				t.Fatalf("the controller's record after its row = %+v, want delivered at %s", done.Controller, clock)
			}
			if done.Architect != got.Architect {
				t.Fatalf("the architect's record after the controller's row = %+v, want it as the architect's row left it: %+v", done.Architect, got.Architect)
			}
		})
	}
}

func TestAWorkspaceNoReaderDeclineStoresItsNoticesOnTheBoardLane(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	noticeTree(t, pool, record.NewStore(), false)
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	decline, err := noReaderDecline("LEGION-1", claim.RoleArchitect, store.PodReleaseLeftPodClose, time.Now().UTC(),
		&runtime.NoWorkspaceReaderError{Issue: "LEGION-1", PodUID: "pod-a", Evidence: []string{"no workspace reader"}}, store.DeclinedWork{})
	if err != nil {
		t.Fatal(err)
	}
	if told, err := st.DeclineLeftPodClose(ctx, "legion", "LEGION-1", decline); err != nil || !told {
		t.Fatalf("record the decline = %t, %v; want the two notices queued", told, err)
	}
	var architect, controller int
	if err := pool.QueryRow(ctx, `select count(*) filter (where kind = 'notice' and lane = 'board'),
		count(*) filter (where kind = 'controller_notice' and lane = 'board')
		from outbox where issue = 'LEGION-1'`).Scan(&architect, &controller); err != nil {
		t.Fatal(err)
	}
	if architect != 1 || controller != 1 {
		t.Fatalf("board notices = %d architect, %d controller; want one each", architect, controller)
	}
}
