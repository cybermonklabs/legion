package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// The notice of a pod no path can read goes to the issue's architect alone, and each row writes how
// it ended on the store's record of that read, since the outbox deletes a row it finishes and the
// record is what says who was told. The store records the read of LEGION-1's pod pod-a with the
// architect's row, as the workspace check does (store.IdleReleaseDecline.NoReader), and queues no
// controller row. The architect's row runs through its executor:
//
//   - its_architect_holds_its_role: the row publishes to the architect's role topic and writes
//     delivered, with the moment, on the architect's record, and nothing is written on the issue;
//   - its_architect_will_not_hold_its_role_again: the architect failed and no start of it is
//     queued, so the row ends undelivered and writes that reason, with no moment, and the notice's
//     words are written on the issue once (writeUnheardPodNotice), however often the row runs.
//
// Then a controller's copy as an earlier release queued it beside the architect's row runs: it
// waits while no registered controller holds its role, and once one does it publishes and writes
// delivered on the controller's record alone. A controller row the read queued, a record of the
// controller's row on the architect's side, or a missing or second message on the issue fails the
// case.
func TestANoticeOfAPodNoPathCanReadGoesToTheArchitectAlone(t *testing.T) {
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
		// written is how many messages the run writes on the issue.
		written int
	}{
		{name: "its_architect_holds_its_role", state: supervise.StateWorking, architect: store.NoReaderDelivered, delivered: true},
		{name: "its_architect_will_not_hold_its_role_again", state: supervise.StateFailed, absent: true,
			architect: "not delivered: its architect legion-legion-legion-1-architect will not hold its role again", written: 1},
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
			architectRow := mustOutboxRow(t, "LEGION-1", architect, clock)
			if told, err := st.DeclineLeftPodClose(ctx, "legion", "LEGION-1", store.IdleReleaseDecline{At: clock, Role: claim.RoleArchitect,
				Reason: pods.DeclineWorkspaceNoReader, PodUID: "pod-a", NoReader: &store.WorkspaceNoReader{Operation: store.PodReleaseLeftPodClose,
					Evidence:  []string{"architect: the shim refused workspace-work in a response frame"},
					Architect: store.IdleReleaseRow{Kind: string(architectRow.Kind), Payload: architectRow.Payload}}}); err != nil || !told {
				t.Fatalf("record the read of pod-a = %t, %v; want its notice queued", told, err)
			}
			count := func(query string) int {
				t.Helper()
				var n int
				if err := pool.QueryRow(ctx, query).Scan(&n); err != nil {
					t.Fatalf("count %q: %v", query, err)
				}
				return n
			}
			const controllerRows = `select count(*) from outbox where kind = 'controller_notice' and payload->>'kind' = 'workspace-no-reader'`
			if n := count(controllerRows); n != 0 {
				t.Fatalf("the read queued %d controller rows of workspace-no-reader, want none: the architect alone is told", n)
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
			if ids.Controller != (store.NoReaderDelivery{}) {
				t.Fatalf("the observation names a controller row %+v, want none", ids.Controller)
			}
			architectRow.ID, architectRow.LeaseToken = ids.Architect.OutboxID, leaseOutboxRow(t, pool, ids.Architect.OutboxID)

			// The row runs twice, as a run whose finish was lost runs again.
			for range 2 {
				if err := runner.notice(ctx, architectRow, architect); err != nil {
					t.Fatalf("run the architect's row: %v", err)
				}
			}
			got := observed()
			if !strings.HasPrefix(got.Architect.Outcome, tc.architect) || got.Architect.DeliveredAt.IsZero() == tc.delivered ||
				(tc.delivered && !got.Architect.DeliveredAt.Equal(clock)) {
				t.Fatalf("the architect's record after its row = %+v, want the outcome %q, with a moment of delivery only where it was delivered", got.Architect, tc.architect)
			}
			if n := count(controllerRows); n != 0 {
				t.Fatalf("the architect's row queued %d controller rows, want none", n)
			}
			const messages = `select count(*) from outbox where kind = 'dispatch_message' and issue = 'LEGION-1'
				and payload->>'body' like '%workspace-no-reader notice%' and payload->>'body' like '%No path of the pod can read its workspace.%'`
			if n := count(messages); n != tc.written {
				t.Fatalf("the architect's row wrote %d messages on the issue with the notice's words, want %d", n, tc.written)
			}

			controller := record.ControllerNotice{Kind: record.WorkspaceNoReaderNotice, Reason: reason}
			controllerRow := mustOutboxRow(t, "LEGION-1", controller, clock)
			if err := pool.QueryRow(ctx, `with copied as (
					insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
					values ($1, 'LEGION-1', $2, 0, now(), '', '') returning id)
				update workspace_no_reader_observations set controller_outbox_id = (select id from copied)
				where issue = 'LEGION-1' and pod_uid = 'pod-a' returning controller_outbox_id`,
				string(controllerRow.Kind), string(controllerRow.Payload)).Scan(&controllerRow.ID); err != nil {
				t.Fatalf("queue the controller's copy as an earlier release did: %v", err)
			}
			controllerRow.LeaseToken = leaseOutboxRow(t, pool, controllerRow.ID)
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
