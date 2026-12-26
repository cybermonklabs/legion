package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestANoticeOfAPodNoPathCanReadRecordsHowItEndedForEachRecipient(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		publishErr error
		architect  string
		delivered  bool
	}{
		{name: "its_architect_takes_the_notice", architect: store.NoReaderDelivered, delivered: true},
		{name: "its_architect_cannot_take_the_delivery_mode", publishErr: notify.ErrRefusedByHolder{Holder: "ses_architect"},
			architect: "not delivered: its architect's session does not take the notice's delivery mode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_architect")
			publisher := &outboxPublisher{err: tc.publishErr}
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
				t.Fatalf("record the read of pod-a = %t, %v; want its architect's notice queued", told, err)
			}
			observed := func() store.NoReaderObservation {
				t.Helper()
				read, err := st.WorkspaceReleaseRecords(ctx, "legion", "LEGION-1")
				if err != nil || len(read.Observations) != 1 {
					t.Fatalf("the records of LEGION-1 = %+v, %v; want the one observation of pod-a", read, err)
				}
				return read.Observations[0]
			}
			controllerRows := func() int {
				t.Helper()
				var rows int
				if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'controller_notice'
					and payload->>'kind' = 'workspace-no-reader'`).Scan(&rows); err != nil {
					t.Fatalf("count the controller's rows: %v", err)
				}
				return rows
			}
			ids := observed()
			if ids.Controller != (store.NoReaderDelivery{}) || controllerRows() != 0 {
				t.Fatalf("the controller's record of the read = %+v and its rows = %d, want neither: the read queues no controller notice", ids.Controller, controllerRows())
			}
			architectRow.ID, architectRow.LeaseToken = ids.Architect.OutboxID, leaseOutboxRow(t, pool, ids.Architect.OutboxID)

			if err := runner.notice(ctx, architectRow, architect); err != nil {
				t.Fatalf("run the architect's row: %v", err)
			}
			got := observed()
			if !strings.HasPrefix(got.Architect.Outcome, tc.architect) || got.Architect.DeliveredAt.IsZero() == tc.delivered ||
				(tc.delivered && !got.Architect.DeliveredAt.Equal(clock)) {
				t.Fatalf("the architect's record after its row = %+v, want the outcome %q, with a moment of delivery only where it was delivered", got.Architect, tc.architect)
			}
			if got.Controller != (store.NoReaderDelivery{}) || controllerRows() != 0 {
				t.Fatalf("the controller's record after the architect's row = %+v and its rows = %d, want neither: the architect's row writes the architect's record alone",
					got.Controller, controllerRows())
			}

			controller := record.ControllerNotice{Kind: record.WorkspaceNoReaderNotice, Reason: reason}
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", controller, clock))
			var legacy int64
			if err := pool.QueryRow(ctx, `select id from outbox where kind = 'controller_notice'
				and payload->>'kind' = 'workspace-no-reader'`).Scan(&legacy); err != nil {
				t.Fatalf("read the controller's row an earlier release queued: %v", err)
			}
			if _, err := pool.Exec(ctx, `update workspace_no_reader_observations set controller_outbox_id = $1
				where issue = 'LEGION-1' and pod_uid = 'pod-a'`, legacy); err != nil {
				t.Fatalf("name the earlier release's controller row %d in the record of pod-a: %v", legacy, err)
			}
			controllerRow := mustOutboxRow(t, "LEGION-1", controller, clock)
			controllerRow.ID, controllerRow.LeaseToken = legacy, leaseOutboxRow(t, pool, legacy)

			runner.settle(ctx, controllerRow, runner.execute(ctx, controllerRow))
			done := observed()
			if done.Controller.OutboxID != legacy || done.Controller.Queued || done.Controller.Outcome != "" || !done.Controller.DeliveredAt.IsZero() {
				t.Fatalf("the controller's record after the earlier release's row = %+v, want row %d kept as history, no longer queued and with no delivery recorded",
					done.Controller, legacy)
			}
			if done.Architect != got.Architect {
				t.Fatalf("the architect's record after the controller's row = %+v, want it as the architect's row left it: %+v", done.Architect, got.Architect)
			}
			if topics := publisher.topics(); len(topics) != 1 || topics[0] != architectTopic(t, "LEGION-1") {
				t.Fatalf("publisher took %v; want just the original architect's delivery attempt", topics)
			}
		})
	}
}
